package workflow

import (
	"context"
	"testing"

	"github.com/magic-lib/go-plat-workflow/workflow/rulegox/components/commnode"
)

type captureNodeLogSaver struct{ got *NodeLogDef }

func (c *captureNodeLogSaver) Create(_ context.Context, def *NodeLogDef) error {
	c.got = def
	return nil
}

// flow_total 汇总日志没有 payload/arguments（空 RawMessage），转换后其余字段不能丢失，避免落库成空记录。
func TestCommnodeNodeLogSaverAdapterKeepsFieldsWithEmptyPayload(t *testing.T) {
	saver := &captureNodeLogSaver{}
	a := commnodeNodeLogSaverAdapter{repo: saver}
	in := &commnode.NodeLogDef{
		Project: "p", Env: "release", Level: "flow_total", Timestamp: 1700000000, DurationMs: 123,
		Payload: []byte{}, TraceID: "trace-1", RootChainID: "R000001", RootChainReleaseID: "R000001@2",
		ChainID: "R000001", ExecID: "exec-1", ErrorMsg: "boom",
	}
	if err := a.CreateNodeLog(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	g := saver.got
	if g == nil {
		t.Fatal("日志未写入")
	}
	if g.Project != "p" || g.Env != "release" || g.Level != "flow_total" || g.Timestamp != 1700000000 ||
		g.DurationMs != 123 || g.TraceID != "trace-1" || g.RootChainID != "R000001" ||
		g.RootChainReleaseID != "R000001@2" || g.ChainID != "R000001" || g.ExecID != "exec-1" || g.ErrorMsg != "boom" {
		t.Fatalf("字段丢失: %+v", g)
	}
	if err := a.CreateNodeLog(context.Background(), nil); err != nil {
		t.Fatalf("nil 日志应忽略: %v", err)
	}
}
