package repo

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/magic-lib/go-plat-workflow/workflow"
)

// stubMySQL 是只返回预设结果集的 database/sql 驱动，并记录执行过的查询 SQL。
type stubMySQL struct {
	cols    []string
	rows    [][]driver.Value
	queries []string
}

func (s *stubMySQL) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (s *stubMySQL) Driver() driver.Driver                        { return nil }
func (s *stubMySQL) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("not supported") }
func (s *stubMySQL) Close() error                                 { return nil }
func (s *stubMySQL) Begin() (driver.Tx, error)                    { return s, nil }
func (s *stubMySQL) Commit() error                                { return nil }
func (s *stubMySQL) Rollback() error                              { return nil }

func (s *stubMySQL) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	s.queries = append(s.queries, query)
	return &stubRows{cols: s.cols, rows: s.rows}, nil
}

type stubRows struct {
	cols []string
	rows [][]driver.Value
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if len(r.rows) == 0 {
		return io.EOF
	}
	copy(dest, r.rows[0])
	r.rows = r.rows[1:]
	return nil
}

func newStubDB(t *testing.T, stub *stubMySQL) *gorm.DB {
	t.Helper()
	conn := sql.OpenDB(stub)
	t.Cleanup(func() { _ = conn.Close() })
	db, err := gorm.Open(mysql.New(mysql.Config{Conn: conn, SkipInitializeWithVersion: true}),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent), DisableAutomaticPing: true})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

var innermostParens = regexp.MustCompile(`\([^()]*\)`)

// outerSQL 去掉括号里的内容（子查询、条件分组），只留最外层语句。
func outerSQL(query string) string {
	for innermostParens.MatchString(query) {
		query = innermostParens.ReplaceAllString(query, "")
	}
	return query
}

// 发布记录、根链、子链的整行带 dsl_json 等大字段，单行超过 sort_buffer_size 时
// 只要整行参与排序 MySQL 就报 1038，因此取整行的语句最外层不能有 ORDER BY；查不到时仍返回各自的 NotFound 错误。
func TestLargeRowQueriesDoNotSortWholeRow(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		call func(db *gorm.DB) error
		want error
	}{
		{"release.GetCurrent", func(db *gorm.DB) error {
			_, err := NewRootChainReleaseRepo(db).GetCurrent(ctx, "p", "R1")
			return err
		}, workflow.ErrReleaseNotFound},
		{"release.GetByVersion", func(db *gorm.DB) error {
			_, err := NewRootChainReleaseRepo(db).GetByVersion(ctx, "p", "R1", "1")
			return err
		}, workflow.ErrReleaseNotFound},
		{"release.DeleteByVersion", func(db *gorm.DB) error {
			return NewRootChainReleaseRepo(db).DeleteByVersion(ctx, "p", "R1", "1")
		}, workflow.ErrReleaseNotFound},
		{"release.ListByChain", func(db *gorm.DB) error {
			_, err := NewRootChainReleaseRepo(db).ListByChain(ctx, "p", "R1")
			return err
		}, nil},
		{"rootChain.GetByKey", func(db *gorm.DB) error {
			_, err := NewRootChainRepo(db).GetByKey(ctx, "p", "k")
			return err
		}, workflow.ErrRootChainNotFound},
		{"rootChain.GetByID", func(db *gorm.DB) error {
			_, err := NewRootChainRepo(db).GetByID(ctx, "R1")
			return err
		}, workflow.ErrRootChainNotFound},
		{"rootChain.GetByProjectID", func(db *gorm.DB) error {
			_, err := NewRootChainRepo(db).GetByProjectID(ctx, "p", "R1")
			return err
		}, workflow.ErrRootChainNotFound},
		{"subChain.GetByID", func(db *gorm.DB) error {
			_, err := NewSubChainRepo(db).GetByID(ctx, "p", "F1")
			return err
		}, workflow.ErrSubChainNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stub := &stubMySQL{cols: []string{"id"}}
			if err := c.call(newStubDB(t, stub)); !errors.Is(err, c.want) {
				t.Errorf("err = %v, want %v", err, c.want)
			}
			if len(stub.queries) != 1 {
				t.Fatalf("queries = %q, want exactly 1", stub.queries)
			}
			if strings.Contains(outerSQL(stub.queries[0]), "ORDER BY") {
				t.Errorf("整行不应参与排序: %s", stub.queries[0])
			}
		})
	}
}

// 条件不是唯一键的单条查询：命中多行时按固定顺序取一行，排序只在只查 id 的子查询里做。
// 同一根链有多条生效记录时取生效时间最新的；根链按 id 取最小的。
func TestNonUniqueLookupPicksOneID(t *testing.T) {
	ctx := context.Background()
	stub := &stubMySQL{cols: []string{"id"}}
	db := newStubDB(t, stub)
	_, _ = NewRootChainReleaseRepo(db).GetCurrent(ctx, "p", "R1")
	_, _ = NewRootChainRepo(db).GetByID(ctx, "R1")
	orders := []string{"effective_at DESC, id DESC", "id"}
	if len(stub.queries) != len(orders) {
		t.Fatalf("queries = %q", stub.queries)
	}
	for i, q := range stub.queries {
		subQuery := regexp.MustCompile("id = \\(SELECT `id` FROM .* ORDER BY " + orders[i] + " LIMIT (\\?|1)\\)")
		if !subQuery.MatchString(q) {
			t.Errorf("应先按 %s 选出一条 id 再取整行: %s", orders[i], q)
		}
		if strings.Count(q, "`deleted_at` IS NULL") != 2 {
			t.Errorf("内外层都应过滤软删除: %s", q)
		}
	}
}

// 发布记录列表：无论数据库按什么顺序返回，结果都按版本号倒序。
func TestReleaseListByChainOrder(t *testing.T) {
	stub := &stubMySQL{
		cols: []string{"id", "version"},
		rows: [][]driver.Value{{int64(1), "2"}, {int64(3), "10"}, {int64(2), "2.10"}, {int64(4), "2.9"}},
	}
	defs, err := NewRootChainReleaseRepo(newStubDB(t, stub)).ListByChain(context.Background(), "p", "R1")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range defs {
		got = append(got, d.Version)
	}
	if want := []string{"10", "2.10", "2.9", "2"}; !slices.Equal(got, want) {
		t.Errorf("versions = %v, want %v", got, want)
	}
}
