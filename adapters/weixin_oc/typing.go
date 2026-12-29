package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func (r *weixinRuntime) getConfig(ctx context.Context, userID string) (map[string]any, error) {
	payload := map[string]any{"base_info": ilinkBaseInfo()}
	if strings.TrimSpace(userID) != "" {
		payload["ilink_user_id"] = strings.TrimSpace(userID)
	}
	data, err := r.requestJSON(ctx, "POST", "ilink/bot/getconfig", nil, payload, true, time.Duration(r.cfg.apiTimeoutMS())*time.Millisecond)
	if err != nil {
		return nil, err
	}
	if !isSuccessPayload(data) {
		return nil, fmt.Errorf("weixin_oc: getconfig error: ret=%d errcode=%d errmsg=%s", getInt64(data, "ret"), getInt64(data, "errcode"), getStr(data, "errmsg"))
	}
	if ticket := strings.TrimSpace(getStr(data, "typing_ticket")); ticket != "" && strings.TrimSpace(userID) != "" {
		r.ticketMu.Lock()
		r.typingTickets[strings.TrimSpace(userID)] = ticket
		r.ticketMu.Unlock()
	}
	return data, nil
}

func (r *weixinRuntime) sendTyping(ctx context.Context, userID string, status int) (map[string]any, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return nil, errors.New("weixin_oc: user_id is required")
	}
	if status == 0 {
		status = 1
	}
	ticket := ""
	r.ticketMu.Lock()
	ticket = r.typingTickets[userID]
	r.ticketMu.Unlock()
	if ticket == "" {
		cfg, err := r.getConfig(ctx, userID)
		if err != nil {
			return nil, err
		}
		ticket = strings.TrimSpace(getStr(cfg, "typing_ticket"))
	}
	if ticket == "" {
		return nil, errors.New("weixin_oc: getconfig returned no typing_ticket")
	}
	payload := map[string]any{
		"base_info":     ilinkBaseInfo(),
		"ilink_user_id": userID,
		"typing_ticket": ticket,
		"status":        status,
	}
	if tok := r.getContextToken(userID); tok != "" {
		payload["context_token"] = tok
	}
	data, err := r.requestJSON(ctx, "POST", "ilink/bot/sendtyping", nil, payload, true, time.Duration(r.cfg.apiTimeoutMS())*time.Millisecond)
	if err != nil {
		return nil, err
	}
	if !isSuccessPayload(data) {
		return nil, fmt.Errorf("weixin_oc: sendtyping error: ret=%d errcode=%d errmsg=%s", getInt64(data, "ret"), getInt64(data, "errcode"), getStr(data, "errmsg"))
	}
	return map[string]any{"ok": true, "status": status}, nil
}

func parseTypingStatus(raw any) int {
	switch v := raw.(type) {
	case string:
		v = strings.ToLower(strings.TrimSpace(v))
		if v == "cancel" || v == "stop" || v == "0" {
			return 2
		}
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	case float64:
		return int(v)
	case int:
		return v
	case jsonNumber:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	return 1
}

type jsonNumber interface {
	Int64() (int64, error)
}
