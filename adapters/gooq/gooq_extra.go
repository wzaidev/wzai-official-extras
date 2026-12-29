package main

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wzaidev/gooq/client"
)

type mediaURLProvider interface {
	GetDownloadURL(ctx context.Context, resourceID string) (string, error)
}

type groupFileURLProvider interface {
	GetGroupFileDownloadURL(ctx context.Context, groupUin int64, fileID string) (string, error)
}

type privateFileURLProvider interface {
	GetPrivateFileDownloadURL(ctx context.Context, friendUin int64, fileID, fileHash string, isSelfSend bool) (string, error)
}

type groupOpsProvider interface {
	SetGroupName(ctx context.Context, groupUin int64, groupName string) error
	SetMemberCard(ctx context.Context, groupUin, memberUin int64, card string) error
	SetMemberMute(ctx context.Context, groupUin, memberUin int64, duration int32) error
	SetMemberAdmin(ctx context.Context, groupUin, memberUin int64, isAdmin bool) error
	SetGroupWholeMute(ctx context.Context, groupUin int64, isMute bool) error
}

type nudgeProvider interface {
	SendGroupNudge(ctx context.Context, groupUin, targetUin int64) error
	SendFriendNudge(ctx context.Context, friendUin int64, isSelf bool) error
}

type renewProvider interface {
	RenewSession(ctx context.Context, options ...client.RenewOptions) error
}

type maintenanceStatusProvider interface {
	SessionMaintenanceStatus() client.SessionMaintenanceStatus
}

func guessGooqMediaMime(name, contentType string, data []byte) string {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	if strings.HasPrefix(ct, "image/") || strings.HasPrefix(ct, "audio/") || strings.HasPrefix(ct, "video/") || ct == "application/pdf" || ct == "application/octet-stream" {
		return ct
	}
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".png"):
		return "image/png"
	case strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(lower, ".gif"):
		return "image/gif"
	case strings.HasSuffix(lower, ".webp"):
		return "image/webp"
	case strings.HasSuffix(lower, ".mp4"):
		return "video/mp4"
	case strings.HasSuffix(lower, ".amr"):
		return "audio/amr"
	case strings.HasSuffix(lower, ".silk"):
		return "audio/silk"
	case strings.HasSuffix(lower, ".pdf"):
		return "application/pdf"
	}
	if len(data) >= 4 {
		switch {
		case data[0] == 0x89 && data[1] == 'P' && data[2] == 'N' && data[3] == 'G':
			return "image/png"
		case data[0] == 0xff && data[1] == 0xd8:
			return "image/jpeg"
		case string(data[:3]) == "GIF":
			return "image/gif"
		}
	}
	return "application/octet-stream"
}

func safeGooqFilename(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "media"
	}
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r) {
			continue
		}
		if b.Len() >= 96 {
			break
		}
		b.WriteRune(r)
	}
	out := strings.Trim(b.String(), ". ")
	if out == "" || out == "." || out == ".." {
		return "media"
	}
	return out
}

func downloadLimitedURL(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, "", errors.New("gooq: invalid media download URL")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("gooq: download media failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("gooq: download media HTTP %d", resp.StatusCode)
	}
	if maxBytes <= 0 {
		maxBytes = 20 << 20
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("gooq: read media failed: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return nil, "", fmt.Errorf("gooq: media exceeds %d bytes", maxBytes)
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// downloadGooqMedia resolves a gooq resource ID to a download URL (generic
// resource URL first, then group/private file APIs) and fetches it with a
// bounded body size.
func downloadGooqMedia(ctx context.Context, cli pcClient, resourceID, groupID, userID, fileHash string, maxBytes int64) ([]byte, string, error) {
	resourceID = strings.TrimSpace(resourceID)
	if resourceID == "" {
		return nil, "", errors.New("gooq: resource_id or file_id is required")
	}
	if strings.HasPrefix(resourceID, "http://") || strings.HasPrefix(resourceID, "https://") {
		return downloadLimitedURL(ctx, resourceID, maxBytes)
	}
	if cli == nil {
		return nil, "", errors.New("gooq: bot is not connected")
	}
	var downloadURL string
	var lastErr error
	if p, ok := cli.(mediaURLProvider); ok {
		if u, err := p.GetDownloadURL(ctx, resourceID); err == nil && strings.TrimSpace(u) != "" {
			downloadURL = u
		} else if err != nil {
			lastErr = err
		}
	}
	if downloadURL == "" && strings.TrimSpace(groupID) != "" {
		if p, ok := cli.(groupFileURLProvider); ok {
			gid, err := parsePositiveID(groupID)
			if err == nil {
				if u, err := p.GetGroupFileDownloadURL(ctx, gid, resourceID); err == nil && strings.TrimSpace(u) != "" {
					downloadURL = u
				} else if err != nil {
					lastErr = err
				}
			}
		}
	}
	if downloadURL == "" && strings.TrimSpace(userID) != "" {
		if p, ok := cli.(privateFileURLProvider); ok {
			uid, err := parsePositiveID(userID)
			if err == nil {
				if u, err := p.GetPrivateFileDownloadURL(ctx, uid, resourceID, fileHash, false); err == nil && strings.TrimSpace(u) != "" {
					downloadURL = u
				} else if err != nil {
					lastErr = err
				}
			}
		}
	}
	if downloadURL == "" {
		if lastErr != nil {
			return nil, "", fmt.Errorf("gooq: resolve media URL failed: %w", lastErr)
		}
		return nil, "", errors.New("gooq: media download is not supported by this gooq client")
	}
	return downloadLimitedURL(ctx, downloadURL, maxBytes)
}

func (c *gooqConn) currentClient() pcClient {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.cli
}

func (c *gooqConn) attachInboundMedia(ctx context.Context, cli pcClient, ev *EventPayload) {
	if ev == nil || ev.Message == nil || cli == nil {
		return
	}
	for i := range ev.Message.Segments {
		seg := &ev.Message.Segments[i]
		switch seg.Type {
		case "image", "record", "video", "file":
		default:
			continue
		}
		resourceID := ""
		if seg.Attach != nil {
			resourceID = strings.TrimSpace(seg.Attach.ID)
		}
		if resourceID == "" {
			resourceID = strings.TrimSpace(firstNonEmpty(seg.Data["id"], seg.Data["file"]))
		}
		if resourceID == "" {
			continue
		}
		data, contentType, err := downloadGooqMedia(ctx, cli, resourceID, ev.GroupID, ev.UserID, seg.Data["hash"], c.cfg.maxMediaBytes())
		if err != nil {
			c.logf("warn", "download inbound %s failed: %v", seg.Type, err)
			continue
		}
		name := strings.TrimSpace(seg.Data["name"])
		if name == "" && seg.Attach != nil {
			name = strings.TrimSpace(seg.Attach.Name)
		}
		if name == "" {
			name = seg.Type + "_" + resourceID
		}
		name = safeGooqFilename(name)
		mime := guessGooqMediaMime(name, contentType, data)
		if seg.Attach == nil {
			seg.Attach = &Attachment{}
		}
		seg.Attach.ID = resourceID
		seg.Attach.Data = data
		seg.Attach.Mime = mime
		seg.Attach.Name = name
		seg.Attach.Size = int64(len(data))
		seg.Data["downloaded"] = "true"
		seg.Data["mime"] = mime
		if dir := strings.TrimSpace(c.cfg.MediaDir); dir != "" {
			sum := sha1.Sum([]byte(resourceID))
			fileName := safeGooqFilename(ev.MessageID) + "_" + safeGooqFilename(strconv.Itoa(i)) + "_" + hex.EncodeToString(sum[:4]) + "_" + name
			path := filepath.Join(dir, fileName)
			if err := writePrivateFile(path, data); err != nil {
				c.logf("warn", "save inbound media failed: %v", err)
			} else {
				seg.Attach.File = path
				seg.Data["file_path"] = path
			}
		}
	}
}

func (c *gooqConn) apiGroupsAndMedia(action string, params map[string]any, cli pcClient) (any, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	switch action {
	case "set_group_name":
		p, ok := cli.(groupOpsProvider)
		if !ok {
			return nil, errors.New("gooq: set_group_name not supported by this gooq client")
		}
		gid, err := parsePositiveID(toStr(params["group_id"]))
		if err != nil {
			return nil, fmt.Errorf("gooq: bad group_id: %w", err)
		}
		name := strings.TrimSpace(paramStr(params, "name", "group_name"))
		if name == "" {
			return nil, errors.New("gooq: name is required")
		}
		if err := p.SetGroupName(ctx, gid, name); err != nil {
			return nil, fmt.Errorf("gooq: set_group_name failed: %w", err)
		}
		return map[string]any{"ok": true}, nil
	case "set_member_card":
		p, ok := cli.(groupOpsProvider)
		if !ok {
			return nil, errors.New("gooq: set_member_card not supported by this gooq client")
		}
		gid, err := parsePositiveID(toStr(params["group_id"]))
		if err != nil {
			return nil, fmt.Errorf("gooq: bad group_id: %w", err)
		}
		uid, err := parsePositiveID(paramStr(params, "user_id", "member_id"))
		if err != nil {
			return nil, fmt.Errorf("gooq: bad user_id: %w", err)
		}
		card := strings.TrimSpace(paramStr(params, "card", "card_name"))
		if err := p.SetMemberCard(ctx, gid, uid, card); err != nil {
			return nil, fmt.Errorf("gooq: set_member_card failed: %w", err)
		}
		return map[string]any{"ok": true}, nil
	case "set_member_mute":
		p, ok := cli.(groupOpsProvider)
		if !ok {
			return nil, errors.New("gooq: set_member_mute not supported by this gooq client")
		}
		gid, err := parsePositiveID(toStr(params["group_id"]))
		if err != nil {
			return nil, fmt.Errorf("gooq: bad group_id: %w", err)
		}
		uid, err := parsePositiveID(paramStr(params, "user_id", "member_id"))
		if err != nil {
			return nil, fmt.Errorf("gooq: bad user_id: %w", err)
		}
		duration := int32(parseInt64Any(paramAny(params, "duration_seconds", "duration")))
		if duration < 0 {
			return nil, errors.New("gooq: duration_seconds must not be negative")
		}
		if err := p.SetMemberMute(ctx, gid, uid, duration); err != nil {
			return nil, fmt.Errorf("gooq: set_member_mute failed: %w", err)
		}
		return map[string]any{"ok": true, "duration_seconds": duration}, nil
	case "set_member_admin":
		p, ok := cli.(groupOpsProvider)
		if !ok {
			return nil, errors.New("gooq: set_member_admin not supported by this gooq client")
		}
		gid, err := parsePositiveID(toStr(params["group_id"]))
		if err != nil {
			return nil, fmt.Errorf("gooq: bad group_id: %w", err)
		}
		uid, err := parsePositiveID(paramStr(params, "user_id", "member_id"))
		if err != nil {
			return nil, fmt.Errorf("gooq: bad user_id: %w", err)
		}
		isAdmin := parseBoolAny(paramAny(params, "admin", "is_admin", "set"))
		if err := p.SetMemberAdmin(ctx, gid, uid, isAdmin); err != nil {
			return nil, fmt.Errorf("gooq: set_member_admin failed: %w", err)
		}
		return map[string]any{"ok": true, "admin": isAdmin}, nil
	case "set_group_whole_mute":
		p, ok := cli.(groupOpsProvider)
		if !ok {
			return nil, errors.New("gooq: set_group_whole_mute not supported by this gooq client")
		}
		gid, err := parsePositiveID(toStr(params["group_id"]))
		if err != nil {
			return nil, fmt.Errorf("gooq: bad group_id: %w", err)
		}
		mute := parseBoolAny(paramAny(params, "mute", "is_mute"))
		if err := p.SetGroupWholeMute(ctx, gid, mute); err != nil {
			return nil, fmt.Errorf("gooq: set_group_whole_mute failed: %w", err)
		}
		return map[string]any{"ok": true, "mute": mute}, nil
	case "send_nudge", "poke", "group_poke", "friend_poke":
		p, ok := cli.(nudgeProvider)
		if !ok {
			return nil, errors.New("gooq: nudge not supported by this gooq client")
		}
		groupID := strings.TrimSpace(toStr(params["group_id"]))
		target := strings.TrimSpace(paramStr(params, "target_id", "user_id", "member_id"))
		if groupID != "" {
			gid, err := parsePositiveID(groupID)
			if err != nil {
				return nil, fmt.Errorf("gooq: bad group_id: %w", err)
			}
			tid, err := parsePositiveID(target)
			if err != nil {
				return nil, fmt.Errorf("gooq: bad target_id: %w", err)
			}
			if err := p.SendGroupNudge(ctx, gid, tid); err != nil {
				return nil, fmt.Errorf("gooq: send_group_nudge failed: %w", err)
			}
			return map[string]any{"ok": true}, nil
		}
		if action == "group_poke" {
			return nil, errors.New("gooq: group_id is required")
		}
		uid, err := parsePositiveID(firstNonEmpty(toStr(params["user_id"]), target))
		if err != nil {
			return nil, fmt.Errorf("gooq: bad user_id: %w", err)
		}
		if err := p.SendFriendNudge(ctx, uid, parseBoolAny(params["is_self"])); err != nil {
			return nil, fmt.Errorf("gooq: send_friend_nudge failed: %w", err)
		}
		return map[string]any{"ok": true}, nil
	case "renew_session":
		p, ok := cli.(renewProvider)
		if !ok {
			return nil, errors.New("gooq: renew_session not supported by this gooq client")
		}
		opts := client.RenewOptions{PreloadContacts: c.cfg.Preload, ExpectedUIN: c.cfg.Uin}
		if err := p.RenewSession(ctx, opts); err != nil {
			return nil, fmt.Errorf("gooq: renew_session failed: %w", err)
		}
		return map[string]any{"ok": true}, nil
	case "download_media":
		resourceID := paramStr(params, "resource_id", "file_id", "id", "url")
		data, contentType, err := downloadGooqMedia(ctx, cli, resourceID, toStr(params["group_id"]), toStr(params["user_id"]), toStr(params["hash"]), c.cfg.maxMediaBytes())
		if err != nil {
			return nil, err
		}
		name := safeGooqFilename(firstNonEmpty(toStr(params["name"]), resourceID))
		mime := guessGooqMediaMime(name, contentType, data)
		out := map[string]any{
			"ok":          true,
			"size":        len(data),
			"mime":        mime,
			"name":        name,
			"data_base64": base64.StdEncoding.EncodeToString(data),
		}
		if dir := strings.TrimSpace(c.cfg.MediaDir); dir != "" {
			path := filepath.Join(dir, name)
			if err := writePrivateFile(path, data); err != nil {
				return nil, fmt.Errorf("gooq: save media failed: %w", err)
			}
			out["file"] = path
		}
		return out, nil
	}
	return nil, nil
}

func firstNonNil(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

func parseInt64Any(v any) int64 {
	switch x := v.(type) {
	case int:
		return int64(x)
	case int64:
		return x
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	}
	return 0
}

func parseBoolAny(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s == "1" || s == "true" || s == "yes" || s == "on"
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	}
	return false
}

func reconnectBackoff(current, base, max time.Duration) time.Duration {
	if base <= 0 {
		base = 3 * time.Second
	}
	if max < base {
		max = base
	}
	if current <= 0 {
		return base
	}
	next := current * 2
	if next > max {
		next = max
	}
	return next
}

func paramAny(params map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := params[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func paramStr(params map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := params[k]; ok {
			if s := strings.TrimSpace(toStr(v)); s != "" {
				return s
			}
		}
	}
	return ""
}
