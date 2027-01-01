package web

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/magic-lib/go-plat-workflow/workflow/repo"
	"github.com/magic-lib/go-plat-workflow/workflow/service"
)

const (
	feishuCallbackPath = "/api/login/feishu/callback"
	// feishuStateCookie 记录本次授权的 state、登录后要回到的页面、是否为绑定，回调时核对，防止伪造登录
	feishuStateCookie   = "wf_feishu_state"
	feishuStateDuration = 10 * time.Minute
	// loginMsgCookie 把回调结果带给页面显示（页面读后即删），不放在地址里，避免别人用链接伪造提示
	loginMsgCookie = "wf_login_msg"
)

// 飞书接口地址，测试时替换
var (
	feishuAuthorizeURL = "https://accounts.feishu.cn/open-apis/authen/v1/authorize"
	feishuTokenURL     = "https://accounts.feishu.cn/oauth/v3/token"
	feishuUserInfoURL  = "https://open.feishu.cn/open-apis/authen/v1/user_info"
)

var feishuHTTPClient = &http.Client{Timeout: 10 * time.Second}

// feishuNoPermission 用户不在飞书应用的可用范围内
const feishuNoPermission = 20010

type feishuUser struct {
	Name      string `json:"name"`
	UnionID   string `json:"union_id"`
	TenantKey string `json:"tenant_key"`
}

// fetchFeishuUser 用授权码换取用户信息。
func fetchFeishuUser(ctx context.Context, s service.LoginSettings, code string) (*feishuUser, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"client_id":     {s.FeishuAppID},
		"client_secret": {s.FeishuAppSecret},
		"code":          {code},
		"redirect_uri":  {s.BaseURL + feishuCallbackPath},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, feishuTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("飞书登录请求: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var token struct {
		Code        int    `json:"code"`
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := doFeishuJSON(req, &token); err != nil {
		return nil, err
	}
	if token.Code == feishuNoPermission {
		return nil, errors.New("你没有该飞书应用的使用权限，请联系管理员把你加入应用的可用范围")
	}
	if token.Code != 0 || token.AccessToken == "" {
		return nil, fmt.Errorf("飞书返回错误 %d：%s %s", token.Code, token.Error, token.Description)
	}

	req, err = http.NewRequestWithContext(ctx, http.MethodGet, feishuUserInfoURL, nil)
	if err != nil {
		return nil, fmt.Errorf("飞书用户信息请求: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token.AccessToken)
	var info struct {
		Code int        `json:"code"`
		Msg  string     `json:"msg"`
		Data feishuUser `json:"data"`
	}
	if err := doFeishuJSON(req, &info); err != nil {
		return nil, err
	}
	if info.Code != 0 {
		return nil, fmt.Errorf("飞书返回错误 %d：%s", info.Code, info.Msg)
	}
	if info.Data.UnionID == "" {
		return nil, errors.New("飞书没有返回用户标识")
	}
	return &info.Data, nil
}

// doFeishuJSON 发请求并解析 JSON。飞书出错时状态码可能不是 200，错误码在响应体里，由调用方判断。
func doFeishuJSON(req *http.Request, out any) error {
	resp, err := feishuHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("连接飞书失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("读取飞书响应: %w", err)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("飞书返回 HTTP %d，内容无法解析", resp.StatusCode)
	}
	return nil
}

// localPath 只允许跳回本站页面，其它地址一律回首页。
func localPath(p string) string {
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "\\\r\n\t") {
		return "/"
	}
	return p
}

// handleLoginOptions 登录页用：当前可以用哪些方式登录。
func (ws *WebServer) handleLoginOptions(w http.ResponseWriter, r *http.Request) {
	s, err := ws.svc.GetLoginSettings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"password": s.PasswordEnabled(), "feishu": s.FeishuEnabled()})
}

// handleFeishuLogin 跳到飞书授权页登录。
func (ws *WebServer) handleFeishuLogin(w http.ResponseWriter, r *http.Request) {
	ws.startFeishuAuth(w, r, false)
}

// handleBindFeishu 已登录用户跳到飞书授权页，把飞书账号绑定到当前账号。
func (ws *WebServer) handleBindFeishu(w http.ResponseWriter, r *http.Request) {
	ws.startFeishuAuth(w, r, true)
}

func (ws *WebServer) startFeishuAuth(w http.ResponseWriter, r *http.Request, bind bool) {
	to := localPath(r.URL.Query().Get("to"))
	s, err := ws.svc.GetLoginSettings(r.Context())
	if err != nil {
		finishFeishuAuth(w, r, to, err)
		return
	}
	if !s.FeishuEnabled() {
		finishFeishuAuth(w, r, to, errors.New("没有启用飞书登录"))
		return
	}
	state, err := genToken()
	if err != nil {
		finishFeishuAuth(w, r, to, err)
		return
	}
	v := url.Values{"state": {state}, "to": {to}}
	if bind {
		v.Set("bind", "1")
	}
	http.SetCookie(w, &http.Cookie{
		Name: feishuStateCookie, Value: v.Encode(), Path: feishuCallbackPath, HttpOnly: true,
		Secure: isHTTPS(r), SameSite: http.SameSiteLaxMode, MaxAge: int(feishuStateDuration.Seconds()),
	})
	q := url.Values{
		"client_id":     {s.FeishuAppID},
		"response_type": {"code"},
		"redirect_uri":  {s.BaseURL + feishuCallbackPath},
		"state":         {state},
	}
	http.Redirect(w, r, feishuAuthorizeURL+"?"+q.Encode(), http.StatusFound)
}

// finishFeishuAuth 回到页面；err 不为空时由页面显示原因。
func finishFeishuAuth(w http.ResponseWriter, r *http.Request, to string, err error) {
	if err != nil {
		log.Warn().Err(err).Msg("feishu login failed")
		setLoginMsg(w, "err:"+err.Error())
	}
	http.Redirect(w, r, to, http.StatusFound)
}

func setLoginMsg(w http.ResponseWriter, msg string) {
	if rs := []rune(msg); len(rs) > 200 {
		msg = string(rs[:200])
	}
	http.SetCookie(w, &http.Cookie{
		Name: loginMsgCookie, Value: url.PathEscape(msg), Path: "/", SameSite: http.SameSiteLaxMode, MaxAge: 60,
	})
}

// handleFeishuCallback 飞书授权后的回调：核对 state，换取用户信息，登录（首次登录自动注册）或绑定。
func (ws *WebServer) handleFeishuCallback(w http.ResponseWriter, r *http.Request) {
	var saved url.Values
	if c, err := r.Cookie(feishuStateCookie); err == nil {
		saved, _ = url.ParseQuery(c.Value) // 解析不了等同于没有，下面 state 核对不通过
	}
	http.SetCookie(w, &http.Cookie{Name: feishuStateCookie, Path: feishuCallbackPath, MaxAge: -1})
	to := localPath(saved.Get("to"))
	finishFeishuAuth(w, r, to, ws.feishuCallback(w, r, saved))
}

func (ws *WebServer) feishuCallback(w http.ResponseWriter, r *http.Request, saved url.Values) error {
	ctx, q := r.Context(), r.URL.Query()
	s, err := ws.svc.GetLoginSettings(ctx)
	if err != nil {
		return err
	}
	if !s.FeishuEnabled() {
		return errors.New("没有启用飞书登录")
	}
	state := saved.Get("state")
	if state == "" || subtle.ConstantTimeCompare([]byte(state), []byte(q.Get("state"))) != 1 {
		return fmt.Errorf("登录已超时，请从 %s 打开页面后重试", s.BaseURL)
	}
	if q.Get("error") == "access_denied" {
		return errors.New("已取消飞书授权")
	}
	if q.Get("code") == "" {
		return errors.New("飞书没有返回授权码，请重试")
	}
	fu, err := fetchFeishuUser(ctx, s, q.Get("code"))
	if err != nil {
		return err
	}
	if err := ws.svc.CheckFeishuTenant(ctx, s.FeishuAppID, fu.TenantKey); err != nil {
		return err
	}

	if saved.Get("bind") == "1" {
		u := ws.currentUserSafe(r)
		if u == nil || u.Status != 1 {
			return errors.New("登录已过期，请重新登录后再绑定飞书")
		}
		if err := ws.svc.UserRepo().BindFeishu(ctx, u.ID, fu.UnionID); err != nil {
			if errors.Is(err, repo.ErrFeishuBound) {
				return err
			}
			return fmt.Errorf("绑定飞书失败: %w", err)
		}
		log.Info().Uint("user_id", u.ID).Msg("user bound feishu")
		setLoginMsg(w, "ok:已绑定飞书，以后可以用飞书登录这个账号")
		return nil
	}

	u, created, err := ws.svc.UserRepo().FindOrCreateFeishuUser(ctx, fu.UnionID, fu.Name)
	if err != nil {
		return fmt.Errorf("飞书用户注册失败: %w", err)
	}
	if created {
		log.Info().Uint("user_id", u.ID).Msg("user registered by feishu")
	}
	if u.Status != 1 {
		return errors.New("账号已被禁用，请联系管理员")
	}
	return ws.startSession(w, r, u)
}

// ============================================================
// 系统设置（仅 admin）
// ============================================================

func (ws *WebServer) handleGetSystemSettings(w http.ResponseWriter, r *http.Request) {
	if ws.requireAdmin(w, r) == nil {
		return
	}
	s, err := ws.svc.GetLoginSettings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// App Secret 不返回，只告诉页面是否已保存
	writeJSON(w, http.StatusOK, map[string]any{"login": map[string]any{
		"mode":                  s.Mode,
		"base_url":              s.BaseURL,
		"feishu_app_id":         s.FeishuAppID,
		"feishu_app_secret_set": s.FeishuAppSecret != "",
		"feishu_callback_path":  feishuCallbackPath,
	}})
}

func (ws *WebServer) handleSaveSystemSettings(w http.ResponseWriter, r *http.Request) {
	admin := ws.requireAdmin(w, r)
	if admin == nil {
		return
	}
	var req struct {
		Login *service.LoginSettings `json:"login"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if req.Login == nil {
		writeError(w, http.StatusBadRequest, "login is required")
		return
	}
	if err := ws.svc.SaveLoginSettings(r.Context(), *req.Login); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, service.ErrLoginSettingsInvalid) {
			status = http.StatusBadRequest
		}
		writeError(w, status, err.Error())
		return
	}
	log.Info().Str("admin", admin.Username).Str("login_mode", req.Login.Mode).Msg("system settings updated")
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
