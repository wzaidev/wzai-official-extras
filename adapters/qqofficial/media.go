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
	"net/url"
	"os"
	"strings"
)

type qqOutMedia struct {
	kind     string // image|record|video|file
	fileType int    // 1 image, 2 video, 3 voice, 4 file
	name     string
	mime     string
	url      string
	file     string
	base64   string
	preInfo  string
}

func qqMediaKind(typ string) (string, int, bool) {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "image", "sticker":
		return "image", 1, true
	case "record", "voice", "audio":
		return "record", 3, true
	case "video":
		return "video", 2, true
	case "file":
		return "file", 4, true
	}
	return "", 0, false
}

func mediaField(data map[string]string, keys ...string) string {
	if data == nil {
		return ""
	}
	for _, k := range keys {
		if v := strings.TrimSpace(data[k]); v != "" {
			return v
		}
	}
	return ""
}

// collectQQOutgoing splits outgoing segments into plain text, reply id and
// rich media (image/voice/video/file) references.
func collectQQOutgoing(segments []Segment) (text string, replyID string, media []qqOutMedia) {
	var b strings.Builder
	for _, s := range segments {
		switch strings.ToLower(strings.TrimSpace(s.Type)) {
		case "text", "markdown", "md":
			b.WriteString(s.Data["text"])
			if t := s.Data["content"]; t != "" && s.Type != "text" {
				b.WriteString(t)
			}
		case "at":
			target := firstNonEmpty(s.Data["qq"], s.Data["user_id"], s.Data["id"])
			if target == "all" {
				b.WriteString("@全体成员")
			} else if target != "" {
				b.WriteString("<@!" + target + ">")
			}
		case "reply":
			if id := firstNonEmpty(s.Data["id"], s.Data["message_id"]); id != "" && replyID == "" {
				replyID = id
			}
		case "image", "record", "voice", "audio", "video", "file", "sticker":
			kind, ft, ok := qqMediaKind(s.Type)
			if !ok {
				continue
			}
			m := qqOutMedia{kind: kind, fileType: ft}
			m.name = mediaField(s.Data, "name", "file_name", "filename")
			m.mime = mediaField(s.Data, "mime", "content_type")
			m.preInfo = mediaField(s.Data, "file_info", "image_key", "file_key")
			m.url = mediaField(s.Data, "url")
			m.file = mediaField(s.Data, "file", "path", "local_file")
			m.base64 = mediaField(s.Data, "base64", "file_base64", "data")
			if s.Attachment != nil {
				if m.name == "" {
					m.name = strings.TrimSpace(s.Attachment.Name)
				}
				if m.mime == "" {
					m.mime = strings.TrimSpace(s.Attachment.Mime)
				}
				if m.url == "" {
					m.url = strings.TrimSpace(s.Attachment.URL)
				}
				if m.file == "" {
					m.file = strings.TrimSpace(s.Attachment.File)
				}
			}
			// A "file" field carrying an http(s) URL is treated as a URL.
			if m.file != "" && (strings.HasPrefix(m.file, "http://") || strings.HasPrefix(m.file, "https://")) {
				if m.url == "" {
					m.url = m.file
				}
				m.file = ""
			}
			if m.file != "" && strings.HasPrefix(m.file, "base64://") {
				if m.base64 == "" {
					m.base64 = strings.TrimPrefix(m.file, "base64://")
				}
				m.file = ""
			}
			if m.url != "" && strings.HasPrefix(m.url, "base64://") {
				if m.base64 == "" {
					m.base64 = strings.TrimPrefix(m.url, "base64://")
				}
				m.url = ""
			}
			if m.preInfo == "" && m.url == "" && m.file == "" && m.base64 == "" {
				continue
			}
			media = append(media, m)
		}
	}
	return strings.TrimRight(b.String(), " \t"), replyID, media
}

func decodeBase64Payload(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if idx := strings.Index(raw, ";base64,"); idx >= 0 {
		raw = raw[idx+len(";base64,"):]
	} else if strings.HasPrefix(raw, "base64://") {
		raw = strings.TrimPrefix(raw, "base64://")
	}
	raw = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		}
		return r
	}, raw)
	if raw == "" {
		return nil, errors.New("empty base64 media")
	}
	if out, err := base64.StdEncoding.DecodeString(raw); err == nil {
		return out, nil
	}
	if out, err := base64.RawStdEncoding.DecodeString(raw); err == nil {
		return out, nil
	}
	if out, err := base64.URLEncoding.DecodeString(raw); err == nil {
		return out, nil
	}
	return nil, errors.New("invalid base64 media")
}

func readLocalMedia(path string, maxBytes int64) ([]byte, error) {
	path = strings.TrimPrefix(strings.TrimSpace(path), "file://")
	if path == "" {
		return nil, errors.New("empty media path")
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat local media: %w", err)
	}
	if st.IsDir() {
		return nil, errors.New("local media path is a directory")
	}
	if st.Size() > maxBytes {
		return nil, fmt.Errorf("media exceeds %d bytes", maxBytes)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open local media: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read local media: %w", err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("media exceeds %d bytes", maxBytes)
	}
	if len(raw) == 0 {
		return nil, errors.New("local media is empty")
	}
	return raw, nil
}

func (c *qqClient) downloadURLBytes(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, "", errors.New("media url must be http(s)")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("build media download: %w", err)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("media download failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("media download HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read media: %w", err)
	}
	if int64(len(raw)) > maxBytes {
		return nil, "", fmt.Errorf("media exceeds %d bytes", maxBytes)
	}
	if len(raw) == 0 {
		return nil, "", errors.New("downloaded media is empty")
	}
	return raw, strings.TrimSpace(resp.Header.Get("Content-Type")), nil
}

func encodeBase64(raw []byte) string {
	return base64.StdEncoding.EncodeToString(raw)
}

func strParam(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case float64:
		return fmt.Sprintf("%.0f", x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	return ""
}

func boolParam(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	switch x := m[key].(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true")
	case float64:
		return x != 0
	}
	return false
}

func mediaNameFromURL(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	if u, err := url.Parse(rawURL); err == nil {
		name := u.Path
		if idx := strings.LastIndex(name, "/"); idx >= 0 {
			name = name[idx+1:]
		}
		if name != "" {
			return name
		}
	}
	return ""
}

func (c *qqClient) resolveMediaBytes(ctx context.Context, m qqOutMedia) ([]byte, string, error) {
	maxBytes := c.cfg.mediaMaxBytes()
	switch {
	case m.base64 != "":
		raw, err := decodeBase64Payload(m.base64)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", adapterName, err)
		}
		if int64(len(raw)) > maxBytes {
			return nil, "", fmt.Errorf("%s: media exceeds %d bytes", adapterName, maxBytes)
		}
		return raw, m.mime, nil
	case m.file != "":
		raw, err := readLocalMedia(m.file, maxBytes)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", adapterName, err)
		}
		return raw, m.mime, nil
	case m.url != "":
		return c.downloadURLBytes(ctx, m.url, maxBytes)
	default:
		return nil, "", fmt.Errorf("%s: media has no data, local file, or url", adapterName)
	}
}

func (c *qqClient) uploadMediaRef(ctx context.Context, scene, targetID string, m qqOutMedia) (string, error) {
	maxBytes := c.cfg.mediaMaxBytes()
	body := map[string]any{
		"file_type":    m.fileType,
		"srv_send_msg": false,
	}
	switch {
	case m.base64 != "":
		raw, err := decodeBase64Payload(m.base64)
		if err != nil {
			return "", fmt.Errorf("%s: %w", adapterName, err)
		}
		if int64(len(raw)) > maxBytes {
			return "", fmt.Errorf("%s: media exceeds %d bytes", adapterName, maxBytes)
		}
		body["file_data"] = base64.StdEncoding.EncodeToString(raw)
	case m.file != "":
		raw, err := readLocalMedia(m.file, maxBytes)
		if err != nil {
			return "", fmt.Errorf("%s: %w", adapterName, err)
		}
		body["file_data"] = base64.StdEncoding.EncodeToString(raw)
	case m.url != "":
		if _, err := url.ParseRequestURI(m.url); err != nil {
			return "", fmt.Errorf("%s: bad media url: %w", adapterName, err)
		}
		body["url"] = m.url
	default:
		return "", fmt.Errorf("%s: media has no data, local file, or url", adapterName)
	}
	p := "/v2/users/" + url.PathEscape(targetID) + "/files"
	if scene == "group" {
		p = "/v2/groups/" + url.PathEscape(targetID) + "/files"
	}
	var out struct {
		FileInfo string `json:"file_info"`
		ID       string `json:"id"`
	}
	if _, err := c.doAPI(ctx, http.MethodPost, p, body, &out); err != nil {
		return "", err
	}
	info := firstNonEmpty(out.FileInfo, out.ID)
	if info == "" {
		return "", fmt.Errorf("%s: media upload returned no file_info", adapterName)
	}
	return info, nil
}

func (c *qqClient) uploadChannelFile(ctx context.Context, channelID, name string, data []byte) (string, error) {
	maxBytes := c.cfg.mediaMaxBytes()
	if int64(len(data)) > maxBytes {
		return "", fmt.Errorf("%s: media exceeds %d bytes", adapterName, maxBytes)
	}
	if len(data) == 0 {
		return "", fmt.Errorf("%s: media is empty", adapterName)
	}
	if strings.TrimSpace(name) == "" {
		name = "media.bin"
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file_image", name)
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(data); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	apiPath := "/channels/" + url.PathEscape(channelID) + "/files"
	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.getToken(ctx, attempt > 0)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+apiPath, bytes.NewReader(buf.Bytes()))
		if err != nil {
			return "", fmt.Errorf("%s: build channel upload: %w", adapterName, err)
		}
		req.Header.Set("Authorization", "QQBot "+token)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := c.http.Do(req)
		if err != nil {
			return "", fmt.Errorf("%s: channel upload failed: %w", adapterName, err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, qqMaxResponseBytes))
		resp.Body.Close()
		if readErr != nil {
			return "", fmt.Errorf("%s: read channel upload: %w", adapterName, readErr)
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.invalidateToken()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", fmt.Errorf("%s: channel upload HTTP %d: %s", adapterName, resp.StatusCode, truncateBody(raw))
		}
		var out struct {
			ID       string `json:"id"`
			FileInfo string `json:"file_info"`
			URL      string `json:"url"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", fmt.Errorf("%s: decode channel upload: %w", adapterName, err)
		}
		id := firstNonEmpty(out.ID, out.FileInfo, out.URL)
		if id == "" {
			return "", fmt.Errorf("%s: channel upload returned no id", adapterName)
		}
		return id, nil
	}
	return "", fmt.Errorf("%s: channel upload failed after token refresh", adapterName)
}
