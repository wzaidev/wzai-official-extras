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
	"path/filepath"
	"strings"
	"time"
)

type larkUserCacheEntry struct {
	name    string
	expires time.Time
}

func larkDecodeBase64(raw string) ([]byte, error) {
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

func larkReadLocal(pathName string, maxBytes int64) ([]byte, error) {
	pathName = strings.TrimPrefix(strings.TrimSpace(pathName), "file://")
	if pathName == "" {
		return nil, errors.New("empty media path")
	}
	st, err := os.Stat(pathName)
	if err != nil {
		return nil, fmt.Errorf("stat local media: %w", err)
	}
	if st.IsDir() {
		return nil, errors.New("local media path is a directory")
	}
	if st.Size() > maxBytes {
		return nil, fmt.Errorf("media exceeds %d bytes", maxBytes)
	}
	f, err := os.Open(pathName)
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

func (c *larkClient) downloadURLBounded(ctx context.Context, rawURL string, maxBytes int64) ([]byte, string, error) {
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

func (c *larkClient) resolveMediaBytes(ctx context.Context, b64, file, rawURL, mime string, maxBytes int64) ([]byte, string, error) {
	switch {
	case b64 != "":
		raw, err := larkDecodeBase64(b64)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", adapterName, err)
		}
		if int64(len(raw)) > maxBytes {
			return nil, "", fmt.Errorf("%s: media exceeds %d bytes", adapterName, maxBytes)
		}
		return raw, mime, nil
	case file != "":
		raw, err := larkReadLocal(file, maxBytes)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", adapterName, err)
		}
		return raw, mime, nil
	case rawURL != "":
		return c.downloadURLBounded(ctx, rawURL, maxBytes)
	default:
		return nil, "", fmt.Errorf("%s: media has no data, local file, or url", adapterName)
	}
}

func larkFileNameFromURL(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	if u, err := url.Parse(rawURL); err == nil {
		base := path.Base(u.Path)
		if base != "." && base != "/" && base != "" {
			return base
		}
	}
	return ""
}

func larkFileTypeFor(name, kind string) string {
	if kind == "audio" {
		return "opus"
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(name)), ".")
	switch ext {
	case "mp4":
		return "mp4"
	case "pdf":
		return "pdf"
	case "doc", "docx":
		return "doc"
	case "xls", "xlsx":
		return "xls"
	case "ppt", "pptx":
		return "ppt"
	default:
		return "stream"
	}
}

func (c *larkClient) uploadFile(ctx context.Context, data []byte, name, fileType string) (string, error) {
	if int64(len(data)) > larkMaxFileBytes {
		return "", fmt.Errorf("%s: file exceeds %d bytes", adapterName, larkMaxFileBytes)
	}
	if len(data) == 0 {
		return "", fmt.Errorf("%s: file is empty", adapterName)
	}
	if strings.TrimSpace(name) == "" {
		name = "file.bin"
	}
	if strings.TrimSpace(fileType) == "" {
		fileType = "stream"
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("file_type", fileType); err != nil {
		return "", err
	}
	if err := mw.WriteField("file_name", name); err != nil {
		return "", err
	}
	fw, err := mw.CreateFormFile("file", name)
	if err != nil {
		return "", err
	}
	if _, err := fw.Write(data); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.getToken(ctx, attempt > 0)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.domainURL()+"/open-apis/im/v1/files", bytes.NewReader(buf.Bytes()))
		if err != nil {
			return "", fmt.Errorf("%s: build file upload: %w", adapterName, err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		resp, err := c.http.Do(req)
		if err != nil {
			return "", fmt.Errorf("%s: file upload failed: %w", adapterName, err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if readErr != nil {
			return "", fmt.Errorf("%s: read file upload response: %w", adapterName, readErr)
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.invalidateToken()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", fmt.Errorf("%s: file upload HTTP %d: %s", adapterName, resp.StatusCode, truncateBody(raw))
		}
		var out struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				FileKey string `json:"file_key"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return "", fmt.Errorf("%s: decode file upload response: %w", adapterName, err)
		}
		if out.Code != 0 {
			return "", fmt.Errorf("%s: file upload error code %d: %s", adapterName, out.Code, out.Msg)
		}
		if out.Data.FileKey == "" {
			return "", fmt.Errorf("%s: file upload returned no file_key", adapterName)
		}
		return out.Data.FileKey, nil
	}
	return "", fmt.Errorf("%s: file upload failed after token refresh", adapterName)
}

func (c *larkClient) downloadMessageResource(ctx context.Context, messageID, fileKey, resourceType string) ([]byte, string, error) {
	messageID = strings.TrimSpace(messageID)
	fileKey = strings.TrimSpace(fileKey)
	if messageID == "" || fileKey == "" {
		return nil, "", fmt.Errorf("%s: message_id and file_key are required", adapterName)
	}
	if resourceType == "" {
		resourceType = "file"
	}
	if resourceType != "image" && resourceType != "file" {
		resourceType = "file"
	}
	maxBytes := c.cfg.maxDownloadBytes()
	apiPath := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/resources/" + url.PathEscape(fileKey) + "?type=" + url.QueryEscape(resourceType)
	for attempt := 0; attempt < 2; attempt++ {
		token, err := c.getToken(ctx, attempt > 0)
		if err != nil {
			return nil, "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.domainURL()+apiPath, nil)
		if err != nil {
			return nil, "", fmt.Errorf("%s: build resource download: %w", adapterName, err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, "", fmt.Errorf("%s: resource download failed: %w", adapterName, err)
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			resp.Body.Close()
			c.invalidateToken()
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			return nil, "", fmt.Errorf("%s: resource download HTTP %d: %s", adapterName, resp.StatusCode, truncateBody(raw))
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
		mime := strings.TrimSpace(resp.Header.Get("Content-Type"))
		resp.Body.Close()
		if readErr != nil {
			return nil, "", fmt.Errorf("%s: read resource: %w", adapterName, readErr)
		}
		if int64(len(raw)) > maxBytes {
			return nil, "", fmt.Errorf("%s: resource exceeds %d bytes", adapterName, maxBytes)
		}
		if len(raw) == 0 {
			return nil, "", fmt.Errorf("%s: resource is empty", adapterName)
		}
		if strings.Contains(mime, "application/json") {
			var apiErr struct {
				Code int    `json:"code"`
				Msg  string `json:"msg"`
			}
			if json.Unmarshal(raw, &apiErr) == nil && apiErr.Code != 0 {
				return nil, "", fmt.Errorf("%s: resource download error code %d: %s", adapterName, apiErr.Code, apiErr.Msg)
			}
		}
		return raw, mime, nil
	}
	return nil, "", fmt.Errorf("%s: resource download failed after token refresh", adapterName)
}

func sanitizeDownloadName(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|' {
			return '_'
		}
		return r
	}, name)
	if name == "" || name == "." || name == ".." {
		return "resource.bin"
	}
	return name
}

func saveDownloadedResource(dir, name string, data []byte) (string, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return "", errors.New("lark: download_dir is not configured")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create download dir: %w", err)
	}
	safe := sanitizeDownloadName(name)
	target := filepath.Join(dir, safe)
	if err := os.WriteFile(target, data, 0o600); err != nil {
		return "", fmt.Errorf("write resource: %w", err)
	}
	return target, nil
}

func (c *larkClient) enrichInboundMedia(ctx context.Context, ev *EventPayload) {
	if ev == nil || ev.Message == nil {
		return
	}
	auto := c.cfg.autoDownloadMedia()
	for i := range ev.Message.Segments {
		seg := &ev.Message.Segments[i]
		resourceType := ""
		switch seg.Type {
		case "image":
			resourceType = "image"
		case "file", "record", "video":
			resourceType = "file"
		default:
			continue
		}
		fileKey := firstNonEmpty(seg.Data["file_key"], seg.Data["fileKey"])
		if fileKey == "" || ev.MessageID == "" {
			continue
		}
		seg.Data["resource_type"] = resourceType
		if !auto {
			continue
		}
		raw, mime, err := c.downloadMessageResource(ctx, ev.MessageID, fileKey, resourceType)
		if err != nil {
			seg.Data["download_error"] = err.Error()
			continue
		}
		seg.Data["size"] = fmt.Sprintf("%d", len(raw))
		if mime != "" {
			seg.Data["mime"] = mime
		}
		if seg.Attachment == nil {
			seg.Attachment = &Attachment{Name: seg.Data["name"], Mime: mime}
		} else if seg.Attachment.Mime == "" {
			seg.Attachment.Mime = mime
		}
		name := firstNonEmpty(seg.Data["name"], larkFileNameFromURL(seg.Attachment.URL))
		if name == "" {
			name = sanitizeDownloadName(fileKey)
		}
		if dir := c.cfg.DownloadDir; dir != "" {
			if saved, err := saveDownloadedResource(dir, name, raw); err == nil {
				seg.Data["file_path"] = saved
				seg.Data["saved_path"] = saved
				if seg.Attachment != nil {
					seg.Attachment.File = saved
				}
			} else {
				seg.Data["download_error"] = err.Error()
			}
		} else {
			seg.Data["base64"] = base64.StdEncoding.EncodeToString(raw)
		}
	}
}

func (c *larkClient) getUserName(ctx context.Context, openID string, force bool) (string, error) {
	openID = strings.TrimSpace(openID)
	if openID == "" {
		return "", errors.New("lark: user open_id is required")
	}
	now := time.Now()
	if !force {
		c.userMu.Lock()
		if entry, ok := c.userCache[openID]; ok && now.Before(entry.expires) {
			c.userMu.Unlock()
			return entry.name, nil
		}
		c.userMu.Unlock()
	}
	var out struct {
		Data struct {
			User struct {
				Name   string `json:"name"`
				OpenID string `json:"open_id"`
			} `json:"user"`
		} `json:"data"`
	}
	apiPath := "/open-apis/contact/v3/users/" + url.PathEscape(openID) + "?user_id_type=open_id"
	if _, err := c.doAPI(ctx, http.MethodGet, apiPath, nil, &out); err != nil {
		return "", err
	}
	name := strings.TrimSpace(out.Data.User.Name)
	if name == "" {
		return "", fmt.Errorf("%s: user info has no name", adapterName)
	}
	c.userMu.Lock()
	c.userCache[openID] = larkUserCacheEntry{
		name:    name,
		expires: now.Add(time.Duration(c.cfg.userCacheSeconds()) * time.Second),
	}
	c.userMu.Unlock()
	return name, nil
}

func fallbackLarkNickname(openID string) string {
	openID = strings.TrimSpace(openID)
	if len(openID) > 8 {
		return openID[:8]
	}
	return openID
}
