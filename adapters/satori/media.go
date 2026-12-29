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
	"os"
	"path/filepath"
	"strings"
	"time"
)

type satoriCacheEntry struct {
	data      any
	expiresAt time.Time
}

type satoriMediaRef struct {
	Src      string
	ID       string
	URL      string
	Name     string
	Mime     string
	Size     int64
	Uploaded bool
}

type satoriUploaded struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

func (c *satoriClient) cacheTTL() time.Duration {
	ttl := time.Duration(c.cfg.CacheTTL) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return ttl
}

func (c *satoriClient) uploadMedia(botID, filename, mime string, data []byte) (*satoriUploaded, error) {
	if len(data) == 0 {
		return nil, errors.New("satori: upload data is empty")
	}
	maxBytes := c.cfg.MaxUploadBytes
	if maxBytes <= 0 {
		maxBytes = 10 << 20
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("satori: upload size %d exceeds max_upload_bytes %d", len(data), maxBytes)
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
		return nil, err
	}
	if _, err := part.Write(data); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	endpoint := strings.TrimRight(c.cfg.APIBaseURL, "/") + "/upload"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &buf)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	login := c.LoginForBot(botID)
	if login.Platform != "" {
		req.Header.Set("satori-platform", login.Platform)
	}
	if login.userID() != "" {
		req.Header.Set("satori-user-id", login.userID())
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("satori: POST /upload HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var env struct {
		Code    *int            `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	raw := json.RawMessage(body)
	if json.Unmarshal(body, &env) == nil {
		if env.Code != nil && *env.Code != 0 {
			return nil, fmt.Errorf("satori: /upload failed code=%d message=%s", *env.Code, env.Message)
		}
		if len(env.Data) > 0 && string(env.Data) != "null" {
			raw = env.Data
		}
	}
	var out satoriUploaded
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("satori: decode /upload: %w", err)
	}
	if out.ID == "" && out.URL == "" {
		return nil, errors.New("satori: /upload returned empty resource")
	}
	return &out, nil
}

func (c *satoriClient) prepareMedia(botID string, seg Segment, kind string) (satoriMediaRef, error) {
	ref := satoriMediaRef{}
	if seg.Attach != nil {
		ref.Name = strings.TrimSpace(seg.Attach.Name)
		ref.Mime = strings.TrimSpace(seg.Attach.Mime)
		ref.Size = seg.Attach.Size
	}
	if ref.Name == "" && seg.Data != nil {
		ref.Name = strings.TrimSpace(seg.Data["name"])
		if ref.Name == "" {
			ref.Name = strings.TrimSpace(seg.Data["title"])
		}
	}
	guessName := func() string {
		if ref.Name != "" {
			return ref.Name
		}
		switch kind {
		case "image":
			return "image.png"
		case "audio", "record":
			return "audio.mp3"
		case "video":
			return "video.mp4"
		default:
			return "file.bin"
		}
	}
	uploadBytes := func(data []byte, name string) error {
		up, err := c.uploadMedia(botID, name, ref.Mime, data)
		if err != nil {
			return err
		}
		ref.ID = up.ID
		ref.URL = up.URL
		ref.Uploaded = true
		ref.Name = name
		ref.Size = int64(len(data))
		if ref.URL != "" {
			ref.Src = ref.URL
		} else {
			ref.Src = ref.ID
		}
		return nil
	}
	if seg.Attach != nil && len(seg.Attach.Data) > 0 {
		if err := uploadBytes(seg.Attach.Data, guessName()); err != nil {
			return ref, err
		}
		return ref, nil
	}
	var refs []string
	if seg.Attach != nil {
		refs = append(refs, seg.Attach.URL, seg.Attach.File)
	}
	if seg.Data != nil {
		refs = append(refs, seg.Data["url"], seg.Data["src"], seg.Data["file"])
	}
	for _, candidate := range refs {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		if strings.HasPrefix(candidate, "http://") || strings.HasPrefix(candidate, "https://") {
			ref.Src = candidate
			ref.URL = candidate
			ref.Name = guessName()
			return ref, nil
		}
		if strings.HasPrefix(candidate, "base64://") {
			data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(candidate, "base64://"))
			if err != nil {
				return ref, fmt.Errorf("satori: decode base64 media: %w", err)
			}
			if err := uploadBytes(data, guessName()); err != nil {
				return ref, err
			}
			return ref, nil
		}
		if strings.HasPrefix(candidate, "data:") {
			if i := strings.Index(candidate, ","); i > 0 {
				meta := candidate[5:i]
				if ref.Mime == "" && strings.HasSuffix(meta, ";base64") {
					ref.Mime = strings.TrimSuffix(meta, ";base64")
				}
				data, err := base64.StdEncoding.DecodeString(candidate[i+1:])
				if err != nil {
					return ref, fmt.Errorf("satori: decode data url: %w", err)
				}
				if err := uploadBytes(data, guessName()); err != nil {
					return ref, err
				}
				return ref, nil
			}
		}
		info, err := os.Stat(candidate)
		if err != nil || info.IsDir() {
			continue
		}
		maxBytes := c.cfg.MaxUploadBytes
		if maxBytes <= 0 {
			maxBytes = 10 << 20
		}
		if info.Size() > maxBytes {
			return ref, fmt.Errorf("satori: local media %s size %d exceeds max_upload_bytes %d", filepath.Base(candidate), info.Size(), maxBytes)
		}
		data, err := os.ReadFile(candidate)
		if err != nil {
			return ref, fmt.Errorf("satori: read local media: %w", err)
		}
		if ref.Name == "" {
			ref.Name = filepath.Base(candidate)
		}
		if err := uploadBytes(data, guessName()); err != nil {
			return ref, err
		}
		return ref, nil
	}
	ref.Name = guessName()
	return ref, nil
}

func (r satoriMediaRef) resource() map[string]any {
	m := map[string]any{}
	if r.ID != "" {
		m["id"] = r.ID
	}
	if r.URL != "" {
		m["url"] = r.URL
	}
	if r.Name != "" {
		m["name"] = r.Name
	}
	if r.Mime != "" {
		m["mime"] = r.Mime
	}
	if r.Size > 0 {
		m["size"] = r.Size
	}
	return m
}

func buildSatoriOutbound(c *satoriClient, botID string, m *Message) (string, []map[string]any, error) {
	var b strings.Builder
	var resources []map[string]any
	for _, s := range m.Segments {
		switch s.Type {
		case "text":
			b.WriteString(xmlEscape(s.Data["text"]))
		case "at":
			id := strings.TrimSpace(s.Data["user_id"])
			if id == "" {
				id = strings.TrimSpace(s.Data["qq"])
			}
			if id != "" {
				b.WriteString(`<at id="` + xmlAttrEscape(id) + `"/>`)
			} else if name := strings.TrimSpace(s.Data["name"]); name != "" {
				b.WriteString(`<at name="` + xmlAttrEscape(name) + `"/>`)
			}
		case "image":
			ref, err := c.prepareMedia(botID, s, "image")
			if err != nil {
				return "", nil, err
			}
			if ref.Uploaded {
				resources = append(resources, ref.resource())
			}
			if ref.Src != "" {
				b.WriteString(`<img src="` + xmlAttrEscape(ref.Src) + `"/>`)
			}
		case "file", "audio", "record", "video":
			tag := s.Type
			kind := s.Type
			if tag == "record" {
				tag = "audio"
			}
			ref, err := c.prepareMedia(botID, s, kind)
			if err != nil {
				return "", nil, err
			}
			if ref.Uploaded {
				resources = append(resources, ref.resource())
			}
			if ref.Src == "" {
				b.WriteString("[" + tag + "]")
				continue
			}
			attr := ` src="` + xmlAttrEscape(ref.Src) + `"`
			if ref.Name != "" {
				attr += ` name="` + xmlAttrEscape(ref.Name) + `"`
			}
			b.WriteString("<" + tag + attr + "/>")
		case "face":
			name := strings.TrimSpace(s.Data["name"])
			if name == "" {
				name = strings.TrimSpace(s.Data["id"])
			}
			if name != "" {
				b.WriteString(xmlEscape("[face:" + name + "]"))
			} else {
				b.WriteString("[face]")
			}
		case "reply":
			id := strings.TrimSpace(s.Data["id"])
			if id == "" {
				id = strings.TrimSpace(s.Data["message_id"])
			}
			if id != "" {
				b.WriteString(`<reply id="` + xmlAttrEscape(id) + `"/>`)
			}
		default:
			if s.Type != "" {
				b.WriteString(xmlEscape("[" + s.Type + "]"))
			}
		}
	}
	return b.String(), resources, nil
}

func (c *satoriClient) getGuild(botID, guildID string) (map[string]any, bool, error) {
	guildID = strings.TrimSpace(guildID)
	if guildID == "" {
		return nil, false, errors.New("satori: guild_id is required")
	}
	key := strings.TrimSpace(botID) + "\x00" + guildID
	now := time.Now()
	c.infoMu.Lock()
	if entry, ok := c.guildCache[key]; ok && now.Before(entry.expiresAt) {
		if data, ok := entry.data.(map[string]any); ok {
			c.infoMu.Unlock()
			return data, true, nil
		}
	}
	c.infoMu.Unlock()
	var out map[string]any
	if _, err := c.postAPI("/guild.get", map[string]any{"guild_id": guildID}, botID, &out); err != nil {
		return nil, false, err
	}
	if out == nil {
		out = map[string]any{}
	}
	if g, ok := out["guild"].(map[string]any); ok && g != nil {
		out = g
	}
	c.infoMu.Lock()
	c.guildCache[key] = satoriCacheEntry{data: out, expiresAt: now.Add(c.cacheTTL())}
	c.infoMu.Unlock()
	return out, false, nil
}

func (c *satoriClient) listGuildMembers(botID, guildID string) ([]map[string]any, bool, error) {
	guildID = strings.TrimSpace(guildID)
	if guildID == "" {
		return nil, false, errors.New("satori: guild_id is required")
	}
	key := strings.TrimSpace(botID) + "\x00" + guildID
	now := time.Now()
	c.infoMu.Lock()
	if entry, ok := c.memberCache[key]; ok && now.Before(entry.expiresAt) {
		if data, ok := entry.data.([]map[string]any); ok {
			c.infoMu.Unlock()
			return data, true, nil
		}
	}
	c.infoMu.Unlock()
	var raw json.RawMessage
	if _, err := c.postAPI("/guild.member.list", map[string]any{"guild_id": guildID}, botID, &raw); err != nil {
		return nil, false, err
	}
	var members []map[string]any
	if err := json.Unmarshal(raw, &members); err != nil {
		var wrap struct {
			Items []map[string]any `json:"items"`
		}
		if err2 := json.Unmarshal(raw, &wrap); err2 != nil {
			return nil, false, fmt.Errorf("satori: decode guild.member.list: %w", err)
		}
		members = wrap.Items
	}
	c.infoMu.Lock()
	c.memberCache[key] = satoriCacheEntry{data: members, expiresAt: now.Add(c.cacheTTL())}
	c.infoMu.Unlock()
	return members, false, nil
}

func memberUserID(m map[string]any) string {
	if u, ok := m["user"].(map[string]any); ok {
		if id := toStr(u["id"]); id != "" {
			return id
		}
	}
	return toStr(m["user_id"])
}

func (c *satoriClient) guildMember(botID, guildID, userID string) (map[string]any, bool, error) {
	guildID = strings.TrimSpace(guildID)
	userID = strings.TrimSpace(userID)
	if guildID == "" || userID == "" {
		return nil, false, errors.New("satori: guild_id and user_id are required")
	}
	key := strings.TrimSpace(botID) + "\x00" + guildID
	now := time.Now()
	c.infoMu.Lock()
	entry, has := c.memberCache[key]
	c.infoMu.Unlock()
	if has && now.Before(entry.expiresAt) {
		if members, ok := entry.data.([]map[string]any); ok {
			for _, m := range members {
				if memberUserID(m) == userID {
					return m, true, nil
				}
			}
		}
	}
	members, cached, err := c.listGuildMembers(botID, guildID)
	if err != nil {
		return nil, false, err
	}
	for _, m := range members {
		if memberUserID(m) == userID {
			return m, cached, nil
		}
	}
	return nil, cached, fmt.Errorf("satori: guild member %s not found", userID)
}

func (c *satoriClient) resolvePrivateChannel(botID, userID string) string {
	if ch := c.privateChannel(botID, userID); ch != "" {
		return ch
	}
	if strings.TrimSpace(userID) == "" {
		return ""
	}
	var out struct {
		ID        string `json:"id"`
		ChannelID string `json:"channel_id"`
		Channel   *struct {
			ID string `json:"id"`
		} `json:"channel"`
	}
	if _, err := c.postAPI("/user.channel.create", map[string]any{"user_id": userID}, botID, &out); err != nil {
		c.log("satori: user.channel.create fallback failed: " + err.Error())
		return ""
	}
	id := out.ID
	if id == "" {
		id = out.ChannelID
	}
	if id == "" && out.Channel != nil {
		id = out.Channel.ID
	}
	if id != "" {
		c.setPrivateChannel(botID, userID, id)
	}
	return id
}
