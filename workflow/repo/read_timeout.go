package repo

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// selectHint 写在 SELECT 后面的 MySQL 优化器提示。
type selectHint string

// Build 实现 clause.Expression；提示由 ModifyStatement 写入，这里不用输出。
func (selectHint) Build(clause.Builder) {}

// ModifyStatement 实现 gorm.StatementModifier。
func (h selectHint) ModifyStatement(stmt *gorm.Statement) {
	c := stmt.Clauses["SELECT"]
	c.AfterNameExpression = clause.Expr{SQL: string(h)}
	stmt.Clauses["SELECT"] = c
}

// withReadLimit 绑定 ctx；ctx 有截止时间时给 SELECT 加 MAX_EXECUTION_TIME，让 MySQL 自己停掉查询。
// 只靠 ctx 超时或取消只会断开连接，库里的查询还会继续跑。比 ctx 晚 1 秒，保证调用方拿到的是 ctx 的超时错误。
func withReadLimit(ctx context.Context, db *gorm.DB) *gorm.DB {
	db = db.WithContext(ctx)
	deadline, ok := ctx.Deadline()
	if !ok {
		return db
	}
	ms := max(time.Until(deadline)+time.Second, time.Millisecond).Milliseconds()
	return db.Clauses(selectHint(fmt.Sprintf("/*+ MAX_EXECUTION_TIME(%d) */", ms)))
}
