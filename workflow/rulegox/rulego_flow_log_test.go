package rulegox

import (
	"errors"
	"testing"

	"github.com/magic-lib/go-plat-utils/logs"
	"github.com/magic-lib/go-plat-workflow/workflow/engine"
	"github.com/rulego/rulego/api/types"
)

// countLogger 只统计写入次数。
type countLogger struct {
	logs.ILogger
	info, errs int
}

func (l *countLogger) Info(...any)  { l.info++ }
func (l *countLogger) Error(...any) { l.errs++ }

// 调试回调只在节点出错时写日志，成功的节点不写。
func TestCommDebugFunctionLogsOnlyErrors(t *testing.T) {
	old, l := engine.MysqlLogger, &countLogger{}
	engine.MysqlLogger = l
	defer func() { engine.MysqlLogger = old }()

	msg := types.NewMsg(0, "TEST", types.JSON, types.NewMetadata(), `{}`)
	commDebugFunction("R000001", types.Out, "N000001", msg, types.Success, nil)
	if l.info != 0 || l.errs != 0 {
		t.Fatalf("success must not log, got info=%d error=%d", l.info, l.errs)
	}
	commDebugFunction("R000001", types.Out, "N000001", msg, types.Failure, errors.New("boom"))
	if l.info != 0 || l.errs != 1 {
		t.Fatalf("failure must log one error, got info=%d error=%d", l.info, l.errs)
	}
}
