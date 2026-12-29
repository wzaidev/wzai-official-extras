package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

type loginFlowState struct {
	State        string    `json:"state"`
	QRCode       string    `json:"qrcode,omitempty"`
	ImageContent string    `json:"qrcode_img_content,omitempty"`
	BotID        string    `json:"bot_id,omitempty"`
	UserID       string    `json:"user_id,omitempty"`
	BaseURL      string    `json:"base_url,omitempty"`
	RedirectHost string    `json:"redirect_host,omitempty"`
	BotToken     string    `json:"-"`
	Error        string    `json:"error,omitempty"`
	UpdatedAt    time.Time `json:"updated_at,omitempty"`
}

func (r *weixinRuntime) setLoginState(st loginFlowState) {
	st.UpdatedAt = time.Now()
	r.loginMu.Lock()
	r.login = st
	r.loginMu.Unlock()
}

func (r *weixinRuntime) loginSnapshot() map[string]any {
	r.loginMu.Lock()
	defer r.loginMu.Unlock()
	out := map[string]any{
		"state": r.login.State,
	}
	if r.login.State == "" {
		out["state"] = "idle"
	}
	if r.login.QRCode != "" {
		out["qrcode"] = r.login.QRCode
	}
	if r.login.ImageContent != "" {
		out["qrcode_img_content"] = r.login.ImageContent
	}
	if r.login.BotID != "" {
		out["bot_id"] = r.login.BotID
	}
	if r.login.UserID != "" {
		out["user_id"] = r.login.UserID
	}
	if r.login.BaseURL != "" {
		out["base_url"] = r.login.BaseURL
	}
	if r.login.RedirectHost != "" {
		out["redirect_host"] = r.login.RedirectHost
	}
	if r.login.Error != "" {
		out["error"] = r.login.Error
	}
	out["token_received"] = r.login.BotToken != ""
	return out
}

func (r *weixinRuntime) validateLoginRedirect(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("weixin_oc: invalid login redirect %q", raw)
	}
	host := strings.ToLower(u.Hostname())
	allowed := map[string]bool{}
	if bu, err := url.Parse(r.cfg.BaseURL.String()); err == nil && bu.Hostname() != "" {
		allowed[strings.ToLower(bu.Hostname())] = true
	}
	for _, h := range r.cfg.AllowedLoginHosts {
		allowed[strings.ToLower(strings.TrimSpace(h))] = true
	}
	if !allowed[host] {
		return fmt.Errorf("weixin_oc: login redirect host %q is not allowed", host)
	}
	return nil
}

func (r *weixinRuntime) fetchLoginQRCode(ctx context.Context) (map[string]any, error) {
	q := url.Values{}
	q.Set("bot_type", "3")
	data, err := r.requestJSON(ctx, "GET", "ilink/bot/get_bot_qrcode", q, nil, false, time.Duration(r.cfg.apiTimeoutMS())*time.Millisecond)
	if err != nil {
		r.setLoginState(loginFlowState{State: "error", Error: err.Error()})
		return nil, err
	}
	if !isSuccessPayload(data) {
		err := fmt.Errorf("weixin_oc: get_bot_qrcode error: ret=%d errcode=%d errmsg=%s", getInt64(data, "ret"), getInt64(data, "errcode"), getStr(data, "errmsg"))
		r.setLoginState(loginFlowState{State: "error", Error: err.Error()})
		return nil, err
	}
	qr := strings.TrimSpace(getStr(data, "qrcode", "qr_code"))
	img := strings.TrimSpace(getStr(data, "qrcode_img_content", "qrcode_img_url", "qrcode_url"))
	if qr == "" && img == "" {
		err := errors.New("weixin_oc: get_bot_qrcode returned no qrcode")
		r.setLoginState(loginFlowState{State: "error", Error: err.Error()})
		return nil, err
	}
	r.setLoginState(loginFlowState{State: "waiting", QRCode: qr, ImageContent: img})
	return map[string]any{
		"ok":                 true,
		"state":              "waiting",
		"qrcode":             qr,
		"qrcode_img_content": img,
	}, nil
}

func (r *weixinRuntime) pollLoginQRCode(ctx context.Context, qrcode, verifyCode string) (map[string]any, error) {
	qrcode = strings.TrimSpace(qrcode)
	if qrcode == "" {
		r.loginMu.Lock()
		qrcode = r.login.QRCode
		r.loginMu.Unlock()
	}
	if qrcode == "" {
		return nil, errors.New("weixin_oc: qrcode is required (call login_qr_get first)")
	}
	q := url.Values{}
	q.Set("qrcode", qrcode)
	if vc := strings.TrimSpace(verifyCode); vc != "" {
		q.Set("verify_code", vc)
	}
	data, err := r.requestJSON(ctx, "GET", "ilink/bot/get_qrcode_status", q, nil, false, time.Duration(r.cfg.apiTimeoutMS())*time.Millisecond)
	if err != nil {
		r.setLoginState(loginFlowState{State: "error", QRCode: qrcode, Error: err.Error()})
		return nil, err
	}
	if !isSuccessPayload(data) {
		err := fmt.Errorf("weixin_oc: get_qrcode_status error: ret=%d errcode=%d errmsg=%s", getInt64(data, "ret"), getInt64(data, "errcode"), getStr(data, "errmsg"))
		r.setLoginState(loginFlowState{State: "error", QRCode: qrcode, Error: err.Error()})
		return nil, err
	}
	rawStatus := strings.ToLower(strings.TrimSpace(getStr(data, "status", "state")))
	baseURL := strings.TrimSpace(getStr(data, "base_url", "ilink_bot_base_url"))
	redirectHost := strings.TrimSpace(getStr(data, "redirect_host"))
	if err := r.validateLoginRedirect(baseURL); err != nil {
		r.setLoginState(loginFlowState{State: "error", QRCode: qrcode, Error: err.Error(), RedirectHost: redirectHost, BaseURL: baseURL})
		return nil, err
	}
	if redirectHost != "" {
		if strings.Contains(redirectHost, "://") {
			if err := r.validateLoginRedirect(redirectHost); err != nil {
				r.setLoginState(loginFlowState{State: "error", QRCode: qrcode, Error: err.Error(), RedirectHost: redirectHost, BaseURL: baseURL})
				return nil, err
			}
		} else {
			host := strings.ToLower(redirectHost)
			ok := false
			if bu, err := url.Parse(r.cfg.BaseURL.String()); err == nil && strings.ToLower(bu.Hostname()) == host {
				ok = true
			}
			for _, h := range r.cfg.AllowedLoginHosts {
				if strings.ToLower(strings.TrimSpace(h)) == host {
					ok = true
				}
			}
			if !ok {
				err := fmt.Errorf("weixin_oc: login redirect host %q is not allowed", host)
				r.setLoginState(loginFlowState{State: "error", QRCode: qrcode, Error: err.Error(), RedirectHost: redirectHost, BaseURL: baseURL})
				return nil, err
			}
		}
	}
	st := loginFlowState{
		QRCode:       qrcode,
		BaseURL:      baseURL,
		RedirectHost: redirectHost,
		BotID:        strings.TrimSpace(getStr(data, "ilink_bot_id", "bot_id")),
		UserID:       strings.TrimSpace(getStr(data, "ilink_user_id", "user_id")),
		BotToken:     strings.TrimSpace(getStr(data, "bot_token", "token")),
	}
	switch rawStatus {
	case "confirmed", "confirm", "success":
		if st.BotToken == "" {
			err := errors.New("weixin_oc: qrcode confirmed but no bot_token returned")
			st.State = "error"
			st.Error = err.Error()
			r.setLoginState(st)
			return nil, err
		}
		st.State = "confirmed"
	case "scanned", "scaned", "scan", "scanned_waiting":
		st.State = "scanned"
	case "expired", "expire", "timeout":
		st.State = "expired"
	case "need_verify_code", "verify_code", "need_verifycode", "verification_required":
		st.State = "need_verify_code"
	case "wait", "waiting", "pending", "":
		st.State = "waiting"
	default:
		st.State = "waiting"
	}
	r.setLoginState(st)
	out := map[string]any{
		"ok":     true,
		"state":  st.State,
		"qrcode": qrcode,
	}
	if st.BotID != "" {
		out["bot_id"] = st.BotID
	}
	if st.UserID != "" {
		out["user_id"] = st.UserID
	}
	if st.BaseURL != "" {
		out["base_url"] = st.BaseURL
	}
	if st.RedirectHost != "" {
		out["redirect_host"] = st.RedirectHost
	}
	if st.State == "confirmed" {
		out["bot_token"] = st.BotToken
	}
	return out, nil
}
