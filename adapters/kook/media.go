package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// uploadAsset uploads raw bytes to KOOK /api/v3/asset/create (multipart field
// "file") and returns the hosted asset URL.
func (c *kookClient) uploadAsset(ctx context.Context, filename, mime string, data []byte) (string, error) {
	if len(data) == 0 {
		return "", errors.New("kook: upload data is empty")
	}
	maxBytes := c.cfg.MaxUploadBytes
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	if int64(len(data)) > maxBytes {
		return "", fmt.Errorf("kook: upload size %d exceeds max_upload_bytes %d", len(data), maxBytes)
	}
	if filename == "" {
		filename = "file.bin"
	}
	if mime == "" {
		mime = http.DetectContentType(data)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, strings.ReplaceAll(filename, `"`, "")))
	h.Set("Content-Type", mime)
	part, err := mw.CreatePart(h)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	endpoint := strings.TrimRight(c.cfg.APIBaseURL, "/") + "/api/v3/asset/create"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bot "+c.cfg.Token)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("kook: POST /api/v3/asset/create HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("kook: decode asset/create: %w", err)
	}
	if out.Code != 0 {
		return "", fmt.Errorf("kook: asset/create failed code=%d message=%s", out.Code, out.Message)
	}
	if strings.TrimSpace(out.Data.URL) == "" {
		return "", errors.New("kook: asset/create returned empty url")
	}
	return out.Data.URL, nil
}

// resolveMediaSource returns a hosted URL for a media segment, uploading bytes
// or local files when needed.
func (c *kookClient) resolveMediaSource(seg Segment, kind string) (string, string, error) {
	name := ""
	if seg.Attach != nil && strings.TrimSpace(seg.Attach.Name) != "" {
		name = strings.TrimSpace(seg.Attach.Name)
	}
	if name == "" && seg.Data != nil {
		name = strings.TrimSpace(seg.Data["name"])
	}
	mime := ""
	if seg.Attach != nil {
		mime = strings.TrimSpace(seg.Attach.Mime)
	}
	guessName := func() string {
		if name != "" {
			return name
		}
		switch kind {
		case "image":
			return "image.png"
		case "audio":
			return "audio.mp3"
		case "video":
			return "video.mp4"
		default:
			return "file.bin"
		}
	}

	if seg.Attach != nil && len(seg.Attach.Data) > 0 {
		u, err := c.uploadAsset(context.Background(), guessName(), mime, seg.Attach.Data)
		return u, guessName(), err
	}
	refs := []string{}
	if seg.Attach != nil {
		refs = append(refs, seg.Attach.URL, seg.Attach.File)
	}
	if seg.Data != nil {
		refs = append(refs, seg.Data["url"], seg.Data["src"], seg.Data["file"])
	}
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" {
			continue
		}
		if strings.HasPrefix(ref, "http://") || strings.HasPrefix(ref, "https://") {
			return ref, guessName(), nil
		}
		if strings.HasPrefix(ref, "base64://") {
			raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ref, "base64://"))
			if err != nil {
				return "", "", fmt.Errorf("kook: decode base64 media: %w", err)
			}
			u, err := c.uploadAsset(context.Background(), guessName(), mime, raw)
			return u, guessName(), err
		}
		if strings.HasPrefix(ref, "data:") {
			if i := strings.Index(ref, ","); i > 0 {
				meta := ref[5:i]
				if strings.HasSuffix(meta, ";base64") {
					if mime == "" {
						mime = strings.TrimSuffix(meta, ";base64")
					}
				}
				raw, err := base64.StdEncoding.DecodeString(ref[i+1:])
				if err != nil {
					return "", "", fmt.Errorf("kook: decode data url: %w", err)
				}
				u, err := c.uploadAsset(context.Background(), guessName(), mime, raw)
				return u, guessName(), err
			}
		}
		// Treat remaining references as local paths (validated against max_upload_bytes).
		info, err := os.Stat(ref)
		if err != nil || info.IsDir() {
			continue
		}
		maxBytes := c.cfg.MaxUploadBytes
		if maxBytes <= 0 {
			maxBytes = 10 << 20
		}
		if info.Size() > maxBytes {
			return "", "", fmt.Errorf("kook: local media %s size %d exceeds max_upload_bytes %d", filepath.Base(ref), info.Size(), maxBytes)
		}
		raw, err := os.ReadFile(ref)
		if err != nil {
			return "", "", fmt.Errorf("kook: read local media: %w", err)
		}
		if name == "" {
			name = filepath.Base(ref)
		}
		u, err := c.uploadAsset(context.Background(), name, mime, raw)
		return u, guessName(), err
	}
	return "", guessName(), nil
}

// extractKookCard finds an outbound card payload either in a raw message
// "card"/"type":"card" field or in a card segment.
func extractKookCard(raw json.RawMessage, msg *Message) (string, bool, error) {
	normalize := func(v any) (string, bool, error) {
		switch x := v.(type) {
		case string:
			s := strings.TrimSpace(x)
			if s == "" {
				return "", false, nil
			}
			var probe any
			if err := json.Unmarshal([]byte(s), &probe); err != nil {
				return "", false, errors.New("kook: card content is not valid JSON")
			}
			return s, true, nil
		default:
			rawBytes, err := json.Marshal(x)
			if err != nil {
				return "", false, err
			}
			return string(rawBytes), true, nil
		}
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		var obj map[string]any
		if json.Unmarshal(raw, &obj) == nil && obj != nil {
			if v, ok := obj["card"]; ok && v != nil {
				return normalize(v)
			}
			if strings.EqualFold(toStr(obj["type"]), "card") {
				for _, k := range []string{"content", "card", "json"} {
					if v, ok := obj[k]; ok && v != nil {
						if s, ok, err := normalize(v); ok || err != nil {
							return s, ok, err
						}
					}
				}
			}
		}
	}
	if msg != nil {
		for _, seg := range msg.Segments {
			if strings.ToLower(strings.TrimSpace(seg.Type)) != "card" {
				continue
			}
			var candidate string
			if seg.Data != nil {
				candidate = firstNonEmptyKook(seg.Data["card"], seg.Data["json"], seg.Data["content"])
			}
			if candidate == "" && seg.Attach != nil {
				candidate = firstNonEmptyKook(seg.Attach.File, string(seg.Attach.Data))
			}
			if candidate == "" {
				return "", false, errors.New("kook: card segment requires data.card or data.json")
			}
			return normalize(candidate)
		}
	}
	return "", false, nil
}

// buildKookOutboundContent renders text/media segments with optional upload.
func buildKookOutboundContent(c *kookClient, m *Message) (string, string, error) {
	var b strings.Builder
	quoteID := ""
	for _, s := range m.Segments {
		switch s.Type {
		case "text":
			b.WriteString(s.Data["text"])
		case "at":
			uid := strings.TrimSpace(s.Data["qq"])
			if uid == "" {
				uid = strings.TrimSpace(s.Data["user_id"])
			}
			if uid == "all" {
				b.WriteString("(met)all(met)")
			} else if uid != "" {
				b.WriteString("(met)" + uid + "(met)")
			} else if name := s.Data["name"]; name != "" {
				b.WriteString("@" + name)
			}
		case "image":
			if c != nil {
				url, _, err := c.resolveMediaSource(s, "image")
				if err != nil {
					return "", "", err
				}
				if url != "" {
					b.WriteString("![image](" + url + ")")
					continue
				}
			} else if ref := SegmentFile(s); ref != "" {
				b.WriteString(ref)
				continue
			}
			b.WriteString("[image]")
		case "file", "audio", "video":
			kind := s.Type
			url := ""
			name := ""
			if c != nil {
				var err error
				url, name, err = c.resolveMediaSource(s, kind)
				if err != nil {
					return "", "", err
				}
			} else {
				url = SegmentFile(s)
			}
			if name == "" {
				name = kind
			}
			if url != "" {
				b.WriteString("[" + name + "](" + url + ")")
			} else {
				b.WriteString("[" + kind + "]")
			}
		case "reply":
			quoteID = strings.TrimSpace(s.Data["id"])
			if quoteID == "" {
				quoteID = strings.TrimSpace(s.Data["message_id"])
			}
		case "card":
			// Handled by extractKookCard.
		default:
			if t := strings.TrimSpace(s.Type); t != "" {
				b.WriteString("[" + t + "]")
			}
		}
	}
	return strings.TrimSpace(b.String()), quoteID, nil
}

type kookRole struct {
	RoleID      int64  `json:"role_id"`
	Name        string `json:"name"`
	Color       int    `json:"color"`
	Position    int    `json:"position"`
	Hoist       bool   `json:"hoist"`
	Mentionable bool   `json:"mentionable"`
	Permissions int64  `json:"permissions"`
}

type kookRoleCacheEntry struct {
	Roles     []kookRole
	ExpiresAt time.Time
}

func (c *kookClient) kookGetJSON(path string, query url.Values, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	endpoint := strings.TrimRight(c.cfg.APIBaseURL, "/") + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bot "+c.cfg.Token)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("kook: GET %s HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var env struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("kook: decode GET %s: %w", path, err)
	}
	if env.Code != 0 {
		return fmt.Errorf("kook: GET %s failed code=%d message=%s", path, env.Code, env.Message)
	}
	if out != nil {
		if len(env.Data) == 0 || string(env.Data) == "null" {
			return nil
		}
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("kook: decode GET %s data: %w", path, err)
		}
	}
	return nil
}

func (c *kookClient) guildRoles(guildID string) ([]kookRole, bool, error) {
	guildID = strings.TrimSpace(guildID)
	if guildID == "" {
		return nil, false, errors.New("kook: guild_id is required")
	}
	now := time.Now()
	c.roleMu.Lock()
	if entry, ok := c.roleCache[guildID]; ok && now.Before(entry.ExpiresAt) {
		roles := append([]kookRole(nil), entry.Roles...)
		c.roleMu.Unlock()
		return roles, true, nil
	}
	c.roleMu.Unlock()

	var raw json.RawMessage
	q := url.Values{}
	q.Set("guild_id", guildID)
	if err := c.kookGetJSON("/api/v3/guild/role/list", q, &raw); err != nil {
		return nil, false, err
	}
	var roles []kookRole
	if err := json.Unmarshal(raw, &roles); err != nil {
		var wrap struct {
			Items []kookRole `json:"items"`
		}
		if err2 := json.Unmarshal(raw, &wrap); err2 != nil {
			return nil, false, fmt.Errorf("kook: decode role list: %w", err)
		}
		roles = wrap.Items
	}
	ttl := time.Duration(c.cfg.RoleCacheTTL) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	c.roleMu.Lock()
	c.roleCache[guildID] = kookRoleCacheEntry{Roles: append([]kookRole(nil), roles...), ExpiresAt: now.Add(ttl)}
	c.roleMu.Unlock()
	return roles, false, nil
}

func (c *kookClient) guildMember(guildID, userID string) (map[string]any, error) {
	guildID = strings.TrimSpace(guildID)
	userID = strings.TrimSpace(userID)
	if guildID == "" || userID == "" {
		return nil, errors.New("kook: guild_id and user_id are required")
	}
	var raw json.RawMessage
	q := url.Values{}
	q.Set("guild_id", guildID)
	q.Set("user_id", userID)
	if err := c.kookGetJSON("/api/v3/guild/user-list", q, &raw); err != nil {
		return nil, err
	}
	type kookGuildUser struct {
		ID       string  `json:"id"`
		Username string  `json:"username"`
		Nickname string  `json:"nickname"`
		Online   bool    `json:"online"`
		Roles    []int64 `json:"roles"`
	}
	var users []kookGuildUser
	if err := json.Unmarshal(raw, &users); err != nil {
		var wrap struct {
			Items []kookGuildUser `json:"items"`
		}
		if err2 := json.Unmarshal(raw, &wrap); err2 != nil {
			return nil, fmt.Errorf("kook: decode guild user list: %w", err)
		}
		users = wrap.Items
	}
	var found *kookGuildUser
	for i := range users {
		if users[i].ID == userID {
			found = &users[i]
			break
		}
	}
	if found == nil && len(users) > 0 {
		found = &users[0]
	}
	if found == nil {
		return nil, fmt.Errorf("kook: guild member %s not found", userID)
	}
	roles, _, roleErr := c.guildRoles(guildID)
	roleNames := make([]string, 0, len(found.Roles))
	for _, rid := range found.Roles {
		name := ""
		for _, r := range roles {
			if r.RoleID == rid {
				name = r.Name
				break
			}
		}
		if name == "" {
			name = itoa64(rid)
		}
		roleNames = append(roleNames, name)
	}
	return map[string]any{
		"guild_id":    guildID,
		"user_id":     found.ID,
		"username":    found.Username,
		"nickname":    found.Nickname,
		"online":      found.Online,
		"roles":       found.Roles,
		"role_names":  roleNames,
		"role_lookup": roleErr == nil,
	}, nil
}
