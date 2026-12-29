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
	"path"
	"strings"
)

var (
	dingtalkDownloadPath = "/v1.0/robot/messageFiles/download"
	dingtalkUploadPath   = "/v1.0/robot/messageFiles/upload"
)

func dingtalkStrParam(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	switch x := m[key].(type) {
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

func dingtalkBoolParam(m map[string]any, key string, fallback bool) bool {
	if m == nil {
		return fallback
	}
	switch x := m[key].(type) {
	case bool:
		return x
	case string:
		if strings.EqualFold(strings.TrimSpace(x), "true") {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(x), "false") {
			return false
		}
	case float64:
		return x != 0
	}
	return fallback
}

type dingtalkOutgoing struct {
	text    string
	images  []string
	media   []dingtalkMedia
	atUsers []string
	quoteID string
}

type dingtalkMedia struct {
	kind   string // image|file|record|video
	url    string
	file   string
	base64 string
	name   string
	mime   string
}

type dingtalkUploadResult struct {
	DownloadCode string
	MediaID      string
	URL          string
	FileName     string
}

func dingtalkMediaKind(typ string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "image", "sticker":
		return "image", true
	case "file":
		return "file", true
	case "record", "voice", "audio":
		return "record", true
	case "video":
		return "video", true
	}
	return "", false
}

func dingtalkField(data map[string]string, keys ...string) string {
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

func collectDingtalkOutgoing(segments []Segment) dingtalkOutgoing {
	var out dingtalkOutgoing
	var b strings.Builder
	seenAt := map[string]bool{}
	for _, s := range segments {
		switch strings.ToLower(strings.TrimSpace(s.Type)) {
		case "text", "markdown", "md":
			text := s.Data["text"]
			if s.Type != "text" && text == "" {
				text = s.Data["content"]
			}
			b.WriteString(text)
		case "at":
			target := firstNonEmpty(s.Data["display"], s.Data["qq"], s.Data["user_id"], s.Data["id"], s.Data["at_user_id"])
			id := firstNonEmpty(s.Data["qq"], s.Data["user_id"], s.Data["id"], s.Data["at_user_id"])
			if id != "" && !seenAt[id] {
				seenAt[id] = true
				out.atUsers = append(out.atUsers, id)
			}
			if target != "" {
				if !strings.HasPrefix(target, "@") {
					target = "@" + target
				}
				if b.Len() > 0 && !strings.HasSuffix(b.String(), " ") {
					b.WriteString(" ")
				}
				b.WriteString(target)
			}
		case "reply":
			if id := firstNonEmpty(s.Data["id"], s.Data["message_id"]); id != "" && out.quoteID == "" {
				out.quoteID = id
			}
		case "image", "file", "record", "voice", "audio", "video":
			kind, ok := dingtalkMediaKind(s.Type)
			if !ok {
				continue
			}
			m := dingtalkMedia{kind: kind}
			m.name = dingtalkField(s.Data, "name", "file_name", "filename")
			m.mime = dingtalkField(s.Data, "mime", "content_type")
			m.url = dingtalkField(s.Data, "url")
			m.file = dingtalkField(s.Data, "file", "path", "local_file")
			m.base64 = dingtalkField(s.Data, "base64", "file_base64", "data")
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
			if m.url == "" && m.file == "" && m.base64 == "" {
				continue
			}
			if kind == "image" && m.url != "" && m.file == "" && m.base64 == "" {
				out.images = append(out.images, m.url)
				continue
			}
			out.media = append(out.media, m)
		}
	}
	out.text = strings.TrimSpace(b.String())
	return out
}

func dingtalkDecodeBase64(raw string) ([]byte, error) {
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
	return nil, errors.New("invalid base64 media")
}

func dingtalkReadLocal(path string, maxBytes int64) ([]byte, error) {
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

func (c *dingtalkClient) fetchMediaURL(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, error) {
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

func (c *dingtalkClient) resolveMediaBytes(ctx context.Context, m dingtalkMedia) ([]byte, string, error) {
	maxBytes := c.cfg.mediaMaxBytes()
	switch {
	case m.base64 != "":
		raw, err := dingtalkDecodeBase64(m.base64)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", adapterName, err)
		}
		if int64(len(raw)) > maxBytes {
			return nil, "", fmt.Errorf("%s: media exceeds %d bytes", adapterName, maxBytes)
		}
		return raw, m.mime, nil
	case m.file != "":
		raw, err := dingtalkReadLocal(m.file, maxBytes)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", adapterName, err)
		}
		return raw, m.mime, nil
	case m.url != "":
		return c.fetchMediaURL(ctx, m.url, maxBytes)
	default:
		return nil, "", fmt.Errorf("%s: media has no data, local file, or url", adapterName)
	}
}

func (c *dingtalkClient) downloadRobotMediaURL(ctx context.Context, downloadCode, fileKey, robotCode string) (string, error) {
	body := map[string]any{}
	if strings.TrimSpace(downloadCode) != "" {
		body["downloadCode"] = strings.TrimSpace(downloadCode)
	}
	if strings.TrimSpace(fileKey) != "" {
		body["fileKey"] = strings.TrimSpace(fileKey)
	}
	if robotCode == "" {
		robotCode = c.cfg.robotCode()
	}
	if robotCode != "" {
		body["robotCode"] = robotCode
	}
	if len(body) == 0 {
		return "", errors.New("dingtalk: download_code or file_key is required")
	}
	var out struct {
		DownloadURL string `json:"downloadUrl"`
		URL         string `json:"url"`
		Data        struct {
			DownloadURL string `json:"downloadUrl"`
			URL         string `json:"url"`
		} `json:"data"`
	}
	if _, err := c.doAPI(ctx, http.MethodPost, dingtalkDownloadPath, body, &out); err != nil {
		return "", err
	}
	u := firstNonEmpty(out.DownloadURL, out.URL, out.Data.DownloadURL, out.Data.URL)
	if u == "" {
		return "", fmt.Errorf("%s: media download API returned no downloadUrl", adapterName)
	}
	return u, nil
}

func (c *dingtalkClient) uploadRobotMedia(ctx context.Context, data []byte, name, mime string) (*dingtalkUploadResult, error) {
	maxBytes := c.cfg.mediaMaxBytes()
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s: media exceeds %d bytes", adapterName, maxBytes)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%s: media is empty", adapterName)
	}
	if strings.TrimSpace(name) == "" {
		name = "media.bin"
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", name)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(data); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	apiURL := strings.TrimRight(dingtalkAPIBase, "/") + dingtalkUploadPath
	if robot := c.cfg.robotCode(); robot != "" {
		apiURL += "?robotCode=" + url.QueryEscape(robot)
	}
	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.getToken(ctx, attempt > 0)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(buf.Bytes()))
		if err != nil {
			return nil, fmt.Errorf("%s: build media upload: %w", adapterName, err)
		}
		req.Header.Set("x-acs-dingtalk-access-token", token)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s: media upload failed: %w", adapterName, err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("%s: read media upload response: %w", adapterName, readErr)
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.invalidateToken()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("%s: media upload HTTP %d: %s", adapterName, resp.StatusCode, truncateBody(raw))
		}
		var out struct {
			DownloadCode string `json:"downloadCode"`
			MediaID      string `json:"mediaId"`
			FileID       string `json:"fileId"`
			URL          string `json:"url"`
			PhotoURL     string `json:"photoURL"`
			FileName     string `json:"fileName"`
			Data         struct {
				DownloadCode string `json:"downloadCode"`
				MediaID      string `json:"mediaId"`
				FileID       string `json:"fileId"`
				URL          string `json:"url"`
				PhotoURL     string `json:"photoURL"`
				FileName     string `json:"fileName"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("%s: decode media upload response: %w", adapterName, err)
		}
		res := &dingtalkUploadResult{
			DownloadCode: firstNonEmpty(out.DownloadCode, out.Data.DownloadCode),
			MediaID:      firstNonEmpty(out.MediaID, out.Data.MediaID, out.FileID, out.Data.FileID),
			URL:          firstNonEmpty(out.URL, out.Data.URL, out.PhotoURL, out.Data.PhotoURL),
			FileName:     firstNonEmpty(out.FileName, out.Data.FileName, name),
		}
		if res.DownloadCode == "" && res.MediaID == "" && res.URL == "" {
			return nil, fmt.Errorf("%s: media upload returned no downloadCode/mediaId/url", adapterName)
		}
		return res, nil
	}
	return nil, fmt.Errorf("%s: media upload failed after token refresh", adapterName)
}

func (c *dingtalkClient) enrichInboundMedia(ctx context.Context, ev *EventPayload, maxBytes int64, downloadBytes bool) {
	if ev == nil || ev.Message == nil {
		return
	}
	for i := range ev.Message.Segments {
		seg := &ev.Message.Segments[i]
		switch seg.Type {
		case "image", "record", "video", "file":
		default:
			continue
		}
		code := firstNonEmpty(seg.Data["download_code"], seg.Data["downloadCode"])
		fileKey := firstNonEmpty(seg.Data["file_key"], seg.Data["fileKey"])
		if code == "" && fileKey == "" {
			continue
		}
		robotCode := firstNonEmpty(seg.Data["robot_code"], ev.BotID)
		downloadURL, err := c.downloadRobotMediaURL(ctx, code, fileKey, robotCode)
		if err != nil {
			seg.Data["download_error"] = err.Error()
			continue
		}
		seg.Data["url"] = downloadURL
		if seg.Data["file"] == "" {
			seg.Data["file"] = downloadURL
		}
		if seg.Attachment == nil {
			seg.Attachment = &Attachment{URL: downloadURL, Name: seg.Data["name"], Mime: seg.Data["mime"]}
		} else {
			seg.Attachment.URL = downloadURL
		}
		if downloadBytes {
			raw, mime, err := c.fetchMediaURL(ctx, downloadURL, maxBytes)
			if err != nil {
				seg.Data["download_error"] = err.Error()
				continue
			}
			seg.Data["base64"] = base64.StdEncoding.EncodeToString(raw)
			seg.Data["size"] = fmt.Sprintf("%d", len(raw))
			if mime != "" {
				seg.Data["mime"] = mime
				seg.Attachment.Mime = mime
			}
			if seg.Data["name"] == "" {
				if u, err := url.Parse(downloadURL); err == nil {
					base := path.Base(u.Path)
					if base != "." && base != "/" && base != "" {
						seg.Data["name"] = base
						seg.Attachment.Name = base
					}
				}
			}
		}
	}
}
