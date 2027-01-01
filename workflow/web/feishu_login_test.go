package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"github.com/magic-lib/go-plat-workflow/workflow/models"
	"github.com/magic-lib/go-plat-workflow/workflow/repo"
	"github.com/magic-lib/go-plat-workflow/workflow/service"
)

func TestLocalPath(t *testing.T) {
	for in, want := range map[string]string{
		"/orch?chain_id=R1&project=p": "/orch?chain_id=R1&project=p",
		"/":                           "/",
		"":                            "/",
		"//evil.com":                  "/",
		"/\\evil.com":                 "/",
		"/\t/evil.com":                "/",
		"https://evil.com":            "/",
		"javascript:alert(1)":         "/",
	} {
		if got := localPath(in); got != want {
			t.Errorf("localPath(%q)=%q, want %q", in, got, want)
		}
	}
}

// mockFeishu 模拟飞书换 token 和取用户信息的接口，授权码 code 对应的用户由 users 给出。
func mockFeishu(t *testing.T, users map[string]feishuUser) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("client_id") != "cli_test" || r.FormValue("client_secret") != "secret_test" ||
			r.FormValue("redirect_uri") != "http://flow.test"+feishuCallbackPath {
			t.Errorf("换 token 的参数不对: %v %v", r.FormValue("client_id"), r.FormValue("redirect_uri"))
		}
		code := r.FormValue("code")
		if _, ok := users[code]; !ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"code":20010,"error":"no_permission"}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"code":0,"access_token":%q}`, code)
	})
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, r *http.Request) {
		u := users[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": u})
	})
	srv := httptest.NewServer(mux)
	oldToken, oldInfo := feishuTokenURL, feishuUserInfoURL
	feishuTokenURL, feishuUserInfoURL = srv.URL+"/token", srv.URL+"/user"
	t.Cleanup(func() {
		srv.Close()
		feishuTokenURL, feishuUserInfoURL = oldToken, oldInfo
	})
}

func TestFetchFeishuUser(t *testing.T) {
	mockFeishu(t, map[string]feishuUser{"c1": {Name: "张三", UnionID: "on_1", TenantKey: "t1"}, "c2": {Name: "没标识"}})
	s := service.LoginSettings{BaseURL: "http://flow.test", FeishuAppID: "cli_test", FeishuAppSecret: "secret_test"}
	u, err := fetchFeishuUser(t.Context(), s, "c1")
	if err != nil || u.Name != "张三" || u.UnionID != "on_1" || u.TenantKey != "t1" {
		t.Fatalf("got %+v %v", u, err)
	}
	if _, err := fetchFeishuUser(t.Context(), s, "c2"); err == nil {
		t.Fatal("没有用户标识应报错")
	}
	if _, err := fetchFeishuUser(t.Context(), s, "bad"); err == nil || !strings.Contains(err.Error(), "可用范围") {
		t.Fatalf("没有应用权限: %v", err)
	}
}

// TestFeishuLoginMySQL 用真实 MySQL 走一遍：自动注册、重名、禁用、绑定、企业校验、切换登录方式。
// 默认跳过；设置 WF_IDSEQ_TEST_DSN 后运行，会改登录设置，只能连临时库。
func TestFeishuLoginMySQL(t *testing.T) {
	dsn := os.Getenv("WF_IDSEQ_TEST_DSN")
	if dsn == "" {
		t.Skip("WF_IDSEQ_TEST_DSN 未设置")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := service.NewWorkflowService(db)
	if err != nil {
		t.Fatal(err)
	}
	ws := &WebServer{svc: svc, mux: http.NewServeMux()}
	ws.registerRoutes()
	h := ws.Handler()
	ctx, tag := t.Context(), fmt.Sprintf("fs%d_", time.Now().UnixNano())

	id := func(s string) string { return tag + s }
	mockFeishu(t, map[string]feishuUser{
		"zhang":  {Name: id("张三"), UnionID: id("on_1"), TenantKey: "t1"},
		"zhang2": {Name: id("张三"), UnionID: id("on_2"), TenantKey: "t1"},
		"li":     {Name: id("李四"), UnionID: id("on_3"), TenantKey: "t1"},
		"other":  {Name: id("外部"), UnionID: id("on_4"), TenantKey: "t2"},
	})
	old, err := repo.NewSystemSettingRepo(db).Get(ctx, "login")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Exec("DELETE FROM wf_user_projects WHERE user_id IN (SELECT id FROM wf_users WHERE username LIKE ?)", tag+"%")
		db.Exec("DELETE FROM wf_user_sessions WHERE user_id IN (SELECT id FROM wf_users WHERE username LIKE ?)", tag+"%")
		db.Exec("DELETE FROM wf_users WHERE username LIKE ?", tag+"%")
		if old == "" {
			db.Exec("DELETE FROM wf_system_settings WHERE name = 'login'")
		} else {
			db.Exec("UPDATE wf_system_settings SET value = ? WHERE name = 'login'", old)
		}
	})

	do := func(method, path, body string, cookies ...*http.Cookie) *http.Response {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for _, c := range cookies {
			r.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Result()
	}
	cookie := func(res *http.Response, name string) *http.Cookie {
		for _, c := range res.Cookies() {
			if c.Name == name && c.Value != "" {
				return c
			}
		}
		return nil
	}
	msg := func(res *http.Response) string {
		if c := cookie(res, loginMsgCookie); c != nil {
			s, _ := url.PathUnescape(c.Value)
			return s
		}
		return ""
	}
	// feishu 走完授权和回调，返回回调的响应
	feishu := func(code, start string, cookies ...*http.Cookie) *http.Response {
		t.Helper()
		res := do("GET", start, "", cookies...)
		loc, err := res.Location()
		if err != nil || !strings.HasPrefix(loc.String(), feishuAuthorizeURL) {
			t.Fatalf("没有跳到飞书: %v %v %s", res.StatusCode, err, msg(res))
		}
		return do("GET", feishuCallbackPath+"?code="+code+"&state="+loc.Query().Get("state"), "",
			append(cookies, cookie(res, feishuStateCookie))...)
	}
	me := func(c *http.Cookie) map[string]any {
		t.Helper()
		res := do("GET", "/api/me", "", c)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("/api/me = %d", res.StatusCode)
		}
		var m map[string]any
		if err := json.NewDecoder(res.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	session := func(name, role string) (*models.UserModel, *http.Cookie) {
		t.Helper()
		// 密码 pw 的 bcrypt 由登录接口校验，这里直接建会话
		u := &models.UserModel{Username: id(name), PasswordHash: "x", Role: role, Status: 1}
		if _, err := svc.UserRepo().CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
		if err := svc.UserRepo().CreateSession(ctx, &models.UserSessionModel{UserID: u.ID, Token: id(name), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		return u, &http.Cookie{Name: sessionCookieName, Value: id(name)}
	}
	_, admin := session("admin", "admin")
	_, viewer := session("viewer", "viewer")

	// 系统设置只有管理员能看、能改，且不返回密钥
	if res := do("GET", "/api/system-settings", "", viewer); res.StatusCode != http.StatusForbidden {
		t.Fatalf("普通用户读系统设置 = %d", res.StatusCode)
	}
	save := func(mode, secret string) {
		t.Helper()
		body := fmt.Sprintf(`{"login":{"mode":%q,"base_url":"http://flow.test","feishu_app_id":"cli_test","feishu_app_secret":%q}}`, mode, secret)
		if res := do("PUT", "/api/system-settings", body, viewer); res.StatusCode != http.StatusForbidden {
			t.Fatalf("普通用户改系统设置 = %d", res.StatusCode)
		}
		if res := do("PUT", "/api/system-settings", body, admin); res.StatusCode != http.StatusOK {
			t.Fatalf("保存系统设置 = %d", res.StatusCode)
		}
	}
	db.Exec("DELETE FROM wf_system_settings WHERE name = 'login'")
	save("password", "secret_test")
	if res := do("GET", "/api/login/feishu", ""); !strings.Contains(msg(res), "没有启用飞书登录") {
		t.Fatalf("未启用飞书时: %q", msg(res))
	}
	save("both", "") // 密钥留空沿用
	var raw strings.Builder
	if err := do("GET", "/api/system-settings", "", admin).Write(&raw); err != nil || strings.Contains(raw.String(), "secret_test") || !strings.Contains(raw.String(), `"feishu_app_secret_set":true`) {
		t.Fatalf("系统设置响应不对: %v %s", err, raw.String())
	}

	// 首次登录自动注册为没有权限的普通用户，并回到原页面
	res := feishu("zhang", "/api/login/feishu?to="+url.QueryEscape("/orch?chain_id=R1"))
	zhang := cookie(res, sessionCookieName)
	if zhang == nil || res.Header.Get("Location") != "/orch?chain_id=R1" {
		t.Fatalf("登录失败: %q %q", msg(res), res.Header.Get("Location"))
	}
	m := me(zhang)
	if m["username"] != id("张三") || m["role"] != "viewer" || m["has_password"] != false || m["can_bind_feishu"] != false || len(m["projects"].([]any)) != 0 {
		t.Fatalf("自动注册的用户不对: %v", m)
	}
	// 再次登录是同一个人；重名的另一个人加后缀
	if m := me(cookie(feishu("zhang", "/api/login/feishu"), sessionCookieName)); m["username"] != id("张三") {
		t.Fatalf("再次登录: %v", m)
	}
	if m := me(cookie(feishu("zhang2", "/api/login/feishu"), sessionCookieName)); m["username"] != id("张三")+"2" || m["nickname"] != id("张三") {
		t.Fatalf("重名: %v", m)
	}
	// 没有密码的用户不能用密码登录
	if res := do("POST", "/api/login", fmt.Sprintf(`{"username":%q,"password":"x"}`, id("张三"))); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无密码用户用密码登录 = %d", res.StatusCode)
	}

	// 别的企业、state 不对、没有应用权限：都不能登录
	if res := feishu("other", "/api/login/feishu"); cookie(res, sessionCookieName) != nil || !strings.Contains(msg(res), "不属于本企业") {
		t.Fatalf("外部企业: %q", msg(res))
	}
	if res := do("GET", feishuCallbackPath+"?code=zhang&state=x", "", &http.Cookie{Name: feishuStateCookie, Value: "state=y&to=/"}); cookie(res, sessionCookieName) != nil || !strings.Contains(msg(res), "超时") {
		t.Fatalf("state 不对: %q", msg(res))
	}
	if res := do("GET", feishuCallbackPath+"?code=zhang&state=", ""); cookie(res, sessionCookieName) != nil {
		t.Fatal("没有 state 不能登录")
	}
	if res := feishu("nobody", "/api/login/feishu"); cookie(res, sessionCookieName) != nil || !strings.Contains(msg(res), "可用范围") {
		t.Fatalf("没有应用权限: %q", msg(res))
	}

	// 绑定：已被自动注册用户占用时拒绝；没占用的绑定后登录到原账号
	if res := feishu("zhang", "/api/me/feishu/bind", viewer); !strings.Contains(msg(res), "已经在用") {
		t.Fatalf("重复绑定: %q", msg(res))
	}
	if m := me(viewer); m["can_bind_feishu"] != true {
		t.Fatalf("绑定前: %v", m)
	}
	if res := feishu("li", "/api/me/feishu/bind", viewer); !strings.HasPrefix(msg(res), "ok:") {
		t.Fatalf("绑定: %q", msg(res))
	}
	if m := me(cookie(feishu("li", "/api/login/feishu"), sessionCookieName)); m["username"] != id("viewer") || m["can_bind_feishu"] != false {
		t.Fatalf("绑定后登录: %v", m)
	}
	if res := do("GET", "/api/me/feishu/bind", ""); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("未登录绑定 = %d", res.StatusCode)
	}

	// 禁用后已有会话立即失效，也不能再登录；不能禁用自己
	zu, err := svc.UserRepo().GetUserByUsername(ctx, id("张三"))
	if err != nil {
		t.Fatal(err)
	}
	if res := do("PUT", fmt.Sprintf("/api/users/%d", zu.ID), `{"status":0}`, admin); res.StatusCode != http.StatusOK {
		t.Fatalf("禁用 = %d", res.StatusCode)
	}
	if res := do("GET", "/api/me", "", zhang); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("禁用后旧会话 = %d", res.StatusCode)
	}
	if res := feishu("zhang", "/api/login/feishu"); cookie(res, sessionCookieName) != nil || !strings.Contains(msg(res), "禁用") {
		t.Fatalf("禁用后登录: %q", msg(res))
	}
	au, err := svc.UserRepo().GetUserByUsername(ctx, id("admin"))
	if err != nil {
		t.Fatal(err)
	}
	if res := do("PUT", fmt.Sprintf("/api/users/%d", au.ID), `{"status":0}`, admin); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("禁用自己 = %d", res.StatusCode)
	}
	// 删除后重新登录是新用户，不沿用原来的用户名
	if res := do("DELETE", fmt.Sprintf("/api/users/%d", zu.ID), "", admin); res.StatusCode != http.StatusOK {
		t.Fatalf("删除 = %d", res.StatusCode)
	}
	if m := me(cookie(feishu("zhang", "/api/login/feishu"), sessionCookieName)); m["username"] != id("张三")+"3" {
		t.Fatalf("删除后重新登录: %v", m)
	}

	// 仅飞书：普通用户不能用密码登录，管理员可以
	for name, want := range map[string]int{"pwuser": http.StatusForbidden, "pwadmin": http.StatusOK} {
		role := map[bool]string{true: "admin", false: "viewer"}[want == http.StatusOK]
		body := fmt.Sprintf(`{"username":%q,"password":"pw123456","role":%q}`, id(name), role)
		if res := do("POST", "/api/users", body, admin); res.StatusCode != http.StatusCreated {
			t.Fatalf("建用户 = %d", res.StatusCode)
		}
		login := fmt.Sprintf(`{"username":%q,"password":"pw123456"}`, id(name))
		save("both", "")
		if res := do("POST", "/api/login", login); res.StatusCode != http.StatusOK {
			t.Fatalf("两种都可以时 %s 密码登录 = %d", name, res.StatusCode)
		}
		save("feishu", "")
		if res := do("POST", "/api/login", login); res.StatusCode != want {
			t.Fatalf("仅飞书时 %s 密码登录 = %d, want %d", name, res.StatusCode, want)
		}
	}
}
