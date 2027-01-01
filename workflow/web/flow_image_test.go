package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func flowImageTestData() *flowShareData {
	at := func(sec int) time.Time { return time.Date(2026, 11, 28, 10, 0, sec, 0, time.UTC) }
	return &flowShareData{
		Project: "demo",
		TraceID: "trace-1",
		Chain: flowShareChain{
			ChainID:         "R000001",
			Name:            "测试<链>",
			NodeIDs:         "N1__a,N2__b,N3__c,N4__d",
			ConnectionsData: `[{"from_id":"N1__a","to_id":"N2__b","type":"Success"},{"from_id":"N2__b","to_id":"N3__c","type":"True"},{"from_id":"N2__b","to_id":"N4__d","type":"False"}]`,
			DSLJSON:         `{"metadata":{"nodes":[{"id":"N2__b","name":"是否P1","type":"custom/Activity","configuration":{"node_config":{"switch_condition":"[responses.is_p1]"}}}]}}`,
		},
		Nodes: []flowShareNode{
			{NodeID: "N1", Name: "取用户", Type: "custom/Activity", Kind: "condition"},
			{NodeID: "N2", Name: "P1", Type: "custom/Activity", Kind: "condition"},
			{NodeID: "N3", Name: "打P1标签", Type: "custom/Activity", Kind: "action"},
			{NodeID: "N4", Name: "其它", Type: "custom/Activity", Kind: "action"},
		},
		Logs: []flowShareLog{
			{ID: 3, NodeID: "N4__d", RelationType: "Success", DurationMs: 12, CreatedAt: at(3), Level: "error", ErrorMsg: "boom"},
			{ID: 1, NodeID: "N1__a", RelationType: "Success", DurationMs: 1500, CreatedAt: at(1)},
			{ID: 2, NodeID: "N2__b", RelationType: "False", DurationMs: 980, CreatedAt: at(2)},
			{ID: 9, NodeID: "", Level: "flow_total", CreatedAt: at(9)},
		},
	}
}

func dotLine(dot, prefix string) string {
	for _, l := range strings.Split(dot, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), prefix) {
			return l
		}
	}
	return ""
}

func TestBuildFlowDot(t *testing.T) {
	dot := buildFlowDot(flowImageTestData(), time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	if !strings.HasPrefix(dot, "digraph flow {") || !strings.HasSuffix(dot, "}\n") {
		t.Fatalf("bad dot:\n%s", dot)
	}
	// 标题文本需转义
	if !strings.Contains(dot, "测试&lt;链&gt;（R000001）") || strings.Contains(dot, "测试<链>") {
		t.Fatalf("title not escaped:\n%s", dot)
	}
	// 走过的连线标红，未走的不标
	if l := dotLine(dot, `"N2__b" -> "N4__d"`); !strings.Contains(l, flowImageTraceColor) || !strings.Contains(l, "False") {
		t.Fatalf("False edge should be on trace: %s", l)
	}
	if l := dotLine(dot, `"N2__b" -> "N3__c"`); strings.Contains(l, flowImageTraceColor) {
		t.Fatalf("True edge should not be on trace: %s", l)
	}
	if l := dotLine(dot, `"N1__a" -> "N2__b"`); !strings.Contains(l, flowImageTraceColor) {
		t.Fatalf("first edge should be on trace: %s", l)
	}
	// 路由节点显示条件与耗时；未执行节点不标红；出错节点虚线
	n2 := dotLine(dot, `"N2__b" [`)
	for _, want := range []string{"[路由] 是否P1", "条件: [responses.is_p1]", "耗时 980ms", flowImageTraceColor} {
		if !strings.Contains(n2, want) {
			t.Fatalf("N2 missing %q: %s", want, n2)
		}
	}
	if l := dotLine(dot, `"N1__a" [`); !strings.Contains(l, "耗时 1.50s") {
		t.Fatalf("N1 duration: %s", l)
	}
	if l := dotLine(dot, `"N3__c" [`); strings.Contains(l, "耗时") || strings.Contains(l, flowImageTraceColor) {
		t.Fatalf("N3 should not be on trace: %s", l)
	}
	if l := dotLine(dot, `"N4__d" [`); !strings.Contains(l, "dashed") || !strings.Contains(l, flowImageErrorColor) {
		t.Fatalf("N4 should be error style: %s", l)
	}
	// 汇总行耗时为 0：总耗时按执行过的节点求和 1500+980+12
	if !strings.Contains(dot, "执行步数: 3，总耗时: 2.49s") {
		t.Fatalf("steps count or total duration missing:\n%s", dot)
	}
}

func TestBuildFlowImageTraceTotalMs(t *testing.T) {
	graph := map[string]bool{"N1__a": true, "N2__b": true, "N3__c": true, "N4__d": true}
	conns := []flowImageConn{{"N1__a", "N2__b", "Success"}}

	// 有耗时的 flow_total 汇总行优先，多条取平均
	d := flowImageTestData()
	d.Logs[3].DurationMs = 4200
	d.Logs = append(d.Logs, flowShareLog{ID: 10, Level: "flow_total", DurationMs: 3800})
	if tr := buildFlowImageTrace(d.Logs, graph, conns); tr.totalMs != 4000 {
		t.Fatalf("flow_total average expected 4000, totalMs = %d", tr.totalMs)
	}

	// 没有汇总行：按节点求和，同一节点多条日志取平均（N1 两次 600/800 → 700，N2 300）
	logs := []flowShareLog{
		{ID: 1, NodeID: "N1__a", DurationMs: 600, Timestamp: 100},
		{ID: 2, NodeID: "N2__b", DurationMs: 300, Timestamp: 101},
		{ID: 3, NodeID: "N1__a", DurationMs: 800, Timestamp: 5000},
	}
	if tr := buildFlowImageTrace(logs, graph, conns); tr.totalMs != 1000 {
		t.Fatalf("node average sum expected 1000, totalMs = %d", tr.totalMs)
	}

	// 没有节点日志：无法计算
	if tr := buildFlowImageTrace(nil, graph, conns); tr.totalMs != -1 {
		t.Fatalf("empty totalMs = %d", tr.totalMs)
	}
}

func TestBuildFlowImageTraceMultiRuns(t *testing.T) {
	d := flowImageTestData()
	at := func(sec int) time.Time { return time.Date(2026, 11, 28, 11, 0, sec, 0, time.UTC) }
	// 同一 trace 第二轮走了 True 分支：与页面一致，两条分支都算走过
	d.Logs = append(d.Logs,
		flowShareLog{ID: 11, NodeID: "N1__a", RelationType: "Success", DurationMs: 100, CreatedAt: at(1)},
		flowShareLog{ID: 12, NodeID: "N2__b", RelationType: "True", DurationMs: 200, CreatedAt: at(2)},
		flowShareLog{ID: 13, NodeID: "N3__c", RelationType: "Success", DurationMs: 300, CreatedAt: at(3)},
	)
	graph := map[string]bool{"N1__a": true, "N2__b": true, "N3__c": true, "N4__d": true}
	conns := []flowImageConn{{"N1__a", "N2__b", "Success"}, {"N2__b", "N3__c", "True"}, {"N2__b", "N4__d", "False"}}
	tr := buildFlowImageTrace(d.Logs, graph, conns)
	if tr.steps != 6 {
		t.Fatalf("steps = %d", tr.steps)
	}
	for _, k := range []string{"N1__a|N2__b", "N2__b|N3__c", "N2__b|N4__d"} {
		if !tr.edges[k] {
			t.Fatalf("edge %s should be on trace: %v", k, tr.edges)
		}
	}
	if got := flowImageDurText(tr.nodes["N2__b"]); got != "980ms / 200ms（2 次，共 1.18s）" {
		t.Fatalf("dur text = %q", got)
	}
}

func TestBuildFlowDotWithoutTrace(t *testing.T) {
	d := flowImageTestData()
	d.TraceID = ""
	d.Logs = nil
	dot := buildFlowDot(d, time.Now())
	if strings.Contains(dot, flowImageTraceColor) || strings.Contains(dot, "耗时") || strings.Contains(dot, "trace_id") {
		t.Fatalf("no trace should not highlight:\n%s", dot)
	}
}

func TestFmtFlowMs(t *testing.T) {
	cases := map[int64]string{0: "0ms", 999: "999ms", 1500: "1.50s", 12345: "12.3s", 61000: "1m1s", 125500: "2m6s"}
	for in, want := range cases {
		if got := fmtFlowMs(in); got != want {
			t.Fatalf("fmtFlowMs(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestFlowImageRouteAuth(t *testing.T) {
	if !isPublicRequest(httptest.NewRequest("GET", "/api/flow-view/image?share=x", nil)) {
		t.Fatal("GET /api/flow-view/image should be public")
	}
	if isPublicRequest(httptest.NewRequest("POST", "/api/flow-view/image", nil)) {
		t.Fatal("only GET of /api/flow-view/image is public")
	}
}

func TestFlowShareImageRejects(t *testing.T) {
	ws := &WebServer{}
	rec := httptest.NewRecorder()
	ws.handleFlowShareImage(rec, httptest.NewRequest("GET", "/api/flow-view/image?share=x&format=gif", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad format code = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	ws.handleFlowShareImage(rec, httptest.NewRequest("GET", "/api/flow-view/image", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing share code = %d", rec.Code)
	}
}

func TestRenderFlowDot(t *testing.T) {
	if _, err := exec.LookPath(flowImageDotBin); err != nil {
		t.Skip("本机未安装 graphviz")
	}
	img, err := renderFlowDot(context.Background(), buildFlowDot(flowImageTestData(), time.Now()), "png")
	if err != nil {
		t.Fatal(err)
	}
	if len(img) < 8 || string(img[1:4]) != "PNG" {
		t.Fatalf("not a png, %d bytes", len(img))
	}
}

// 淡蓝只给 custom/CondSwitch；普通 Activity 带 switch_condition 仍按 kind 着色，只保留「[路由]」标记。
func TestBuildFlowDot_CondSwitchOnlyBlue(t *testing.T) {
	d := flowImageTestData()
	d.Chain.NodeIDs = "N2__b,N5__e"
	d.Chain.ConnectionsData = `[{"from_id":"N2__b","to_id":"N5__e","type":"Success"}]`
	d.Nodes = append(d.Nodes, flowShareNode{NodeID: "N5", Name: "分支", Type: "custom/CondSwitch", Kind: "condition"})
	d.Logs = nil
	dot := buildFlowDot(d, time.Now())

	activity := dotLine(dot, `"N2__b" [`)
	if !strings.Contains(activity, flowImageKindPalette["condition"].fill) || strings.Contains(activity, flowImageCondSwitchPalette.fill) {
		t.Fatalf("activity with switch_condition should use kind color, got: %s", activity)
	}
	if !strings.Contains(activity, "[路由] 是否P1") {
		t.Fatalf("activity with switch_condition should keep route mark: %s", activity)
	}
	condSwitch := dotLine(dot, `"N5__e" [`)
	if !strings.Contains(condSwitch, flowImageCondSwitchPalette.fill) {
		t.Fatalf("CondSwitch should be blue: %s", condSwitch)
	}
}

// 子链按大类与普通节点同配色（没有大类按查询）、同边框，并显示 SubChainId 和实例 Id
func TestBuildFlowDot_SubChainKind(t *testing.T) {
	d := flowImageTestData()
	d.Chain.NodeIDs = ""
	d.Chain.SubChainIDs = "F1__a,F2__b,F3__c"
	d.Chain.ConnectionsData = "[]"
	d.SubChains = []flowShareSubChain{{ChainID: "F1", Kind: "condition"}, {ChainID: "F2", Kind: "action"}}
	d.Logs = nil
	dot := buildFlowDot(d, time.Now())
	for id, kind := range map[string]string{"F1__a": "condition", "F2__b": "action", "F3__c": "condition"} {
		l := dotLine(dot, `"`+id+`" [`)
		pal := flowImageKindPalette[kind]
		if !strings.Contains(l, pal.fill) || !strings.Contains(l, pal.stroke) || strings.Contains(l, "penwidth") {
			t.Errorf("%s 应为 %s 配色、不单独加粗边框: %s", id, kind, l)
		}
		if !strings.Contains(l, "SubChainId: "+flowBaseID(id)+"<") || !strings.Contains(l, ">Id: "+id+"<") {
			t.Errorf("%s 应显示 SubChainId 和 Id: %s", id, l)
		}
	}
}
