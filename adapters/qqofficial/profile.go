package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

func (c *qqClient) respondInteraction(ctx context.Context, interactionID string, data map[string]any) (map[string]any, error) {
	interactionID = strings.TrimSpace(interactionID)
	if interactionID == "" {
		return nil, fmt.Errorf("%s: interaction_id is required", adapterName)
	}
	body := map[string]any{"code": 0}
	if data != nil {
		body["data"] = data
	}
	apiPath := "/interactions/" + url.PathEscape(interactionID)
	var out map[string]any
	if _, err := c.doAPI(ctx, http.MethodPut, apiPath, body, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

type qqProfileCacheEntry struct {
	profile qqUserProfile
	expires time.Time
}

type qqUserProfile struct {
	ID       string `json:"id,omitempty"`
	Nickname string `json:"nickname,omitempty"`
	Role     string `json:"role,omitempty"`
	Avatar   string `json:"avatar,omitempty"`
}

// getUserProfile queries GET /v2/users/{openid}/info and caches successful
// lookups for profile_cache_seconds.
func (c *qqClient) getUserProfile(ctx context.Context, openID string, force bool) (qqUserProfile, error) {
	openID = strings.TrimSpace(openID)
	if openID == "" {
		return qqUserProfile{}, fmt.Errorf("%s: user_id is required", adapterName)
	}
	now := time.Now()
	if !force {
		c.profileMu.Lock()
		if entry, ok := c.profileCache[openID]; ok && now.Before(entry.expires) {
			c.profileMu.Unlock()
			return entry.profile, nil
		}
		c.profileMu.Unlock()
	}
	var out struct {
		ID         string `json:"id"`
		OpenID     string `json:"openid"`
		Username   string `json:"username"`
		Nickname   string `json:"nickname"`
		Role       string `json:"role"`
		MemberRole string `json:"member_role"`
		Avatar     string `json:"avatar"`
		Data       struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Nickname string `json:"nickname"`
			Role     string `json:"role"`
			Avatar   string `json:"avatar"`
		} `json:"data"`
	}
	apiPath := "/v2/users/" + url.PathEscape(openID) + "/info"
	if _, err := c.doAPI(ctx, http.MethodGet, apiPath, nil, &out); err != nil {
		return qqUserProfile{}, err
	}
	profile := qqUserProfile{
		ID:       firstNonEmpty(out.ID, out.Data.ID, out.OpenID, openID),
		Nickname: firstNonEmpty(out.Username, out.Nickname, out.Data.Username, out.Data.Nickname),
		Role:     firstNonEmpty(out.Role, out.MemberRole, out.Data.Role),
		Avatar:   firstNonEmpty(out.Avatar, out.Data.Avatar),
	}
	if profile.Nickname == "" && profile.Role == "" && profile.Avatar == "" {
		return qqUserProfile{}, fmt.Errorf("%s: user info response has no profile fields", adapterName)
	}
	c.profileMu.Lock()
	c.profileCache[openID] = qqProfileCacheEntry{
		profile: profile,
		expires: now.Add(time.Duration(c.cfg.profileCacheSeconds()) * time.Second),
	}
	c.profileMu.Unlock()
	return profile, nil
}

// enrichQQEvent fills missing sender nickname/role from the cached profile
// lookup. Failures are non-fatal and leave the event unchanged.
func (in *qqInstance) enrichQQEvent(ctx context.Context, ev *EventPayload) {
	if ev == nil || ev.Kind != "" && ev.Kind != "message" {
		return
	}
	if !in.cfg.profileEnrichmentEnabled() || ev.UserID == "" {
		return
	}
	if strings.TrimSpace(ev.Sender.Nickname) != "" && strings.TrimSpace(ev.Sender.Role) != "" {
		return
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	profile, err := in.client.getUserProfile(lookupCtx, ev.UserID, false)
	if err != nil {
		return
	}
	if strings.TrimSpace(ev.Sender.Nickname) == "" {
		ev.Sender.Nickname = profile.Nickname
	}
	if strings.TrimSpace(ev.Sender.Role) == "" {
		ev.Sender.Role = profile.Role
	}
}
