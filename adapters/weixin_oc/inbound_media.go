package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func guessMediaMime(segType, name string, data []byte) string {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".png") || (len(data) > 3 && string(data[:4]) == "\x89PNG"):
		return "image/png"
	case strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg") || (len(data) > 2 && data[0] == 0xff && data[1] == 0xd8):
		return "image/jpeg"
	case strings.HasSuffix(lower, ".gif") || (len(data) > 2 && string(data[:3]) == "GIF"):
		return "image/gif"
	case strings.HasSuffix(lower, ".webp") || (len(data) > 11 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP"):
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
	switch segType {
	case "image":
		return "image/png"
	case "voice":
		return "audio/silk"
	case "video":
		return "video/mp4"
	default:
		return "application/octet-stream"
	}
}

func defaultMediaName(segType, messageID string) string {
	ext := ".bin"
	switch segType {
	case "image":
		ext = ".jpg"
	case "voice":
		ext = ".silk"
	case "video":
		ext = ".mp4"
	case "file":
		ext = ".bin"
	}
	return safeFileComponent(messageID) + "_" + segType + ext
}

func safeFileComponent(s string) string {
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

func writePrivateMediaFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (r *weixinRuntime) downloadInboundMedia(ctx context.Context, segType, ref, aesKeyValue string) ([]byte, error) {
	if strings.TrimSpace(ref) == "" {
		return nil, errors.New("media URL is empty")
	}
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ref, nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch media: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("fetch media: HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMediaBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read media: %w", err)
	}
	if int64(len(raw)) > maxMediaBytes {
		return nil, errors.New("media too large")
	}
	if strings.TrimSpace(aesKeyValue) != "" {
		plain, err := decryptMediaPayload(raw, aesKeyValue)
		if err != nil {
			return nil, fmt.Errorf("decrypt media: %w", err)
		}
		return plain, nil
	}
	return raw, nil
}

func (r *weixinRuntime) attachInboundMedia(ctx context.Context, ev *EventPayload) {
	if ev == nil || ev.Message == nil {
		return
	}
	for i := range ev.Message.Segments {
		seg := &ev.Message.Segments[i]
		if seg.Type != "image" && seg.Type != "voice" && seg.Type != "file" && seg.Type != "video" {
			continue
		}
		ref := strings.TrimSpace(seg.Data["url"])
		if ref == "" && strings.TrimSpace(seg.Data["encrypt_query_param"]) != "" {
			ref = buildCDNDownloadURL(r.cfg.CDNBaseURL.String(), seg.Data["encrypt_query_param"])
		}
		if ref == "" {
			continue
		}
		ref = resolveMediaRefAgainstBase(r.cfg.CDNBaseURL.String(), ref)
		data, err := r.downloadInboundMedia(ctx, seg.Type, ref, seg.Data["aes_key"])
		if err != nil {
			r.logf("warn", "download inbound %s failed: %v", seg.Type, err)
			continue
		}
		name := strings.TrimSpace(seg.Data["name"])
		if name == "" && seg.Attach != nil {
			name = strings.TrimSpace(seg.Attach.Name)
		}
		if name == "" || name == "image" {
			name = defaultMediaName(seg.Type, ev.MessageID)
		} else {
			name = safeFileComponent(name)
		}
		mime := guessMediaMime(seg.Type, name, data)
		if seg.Attach == nil {
			seg.Attach = &Attachment{}
		}
		seg.Attach.Data = data
		seg.Attach.Mime = mime
		seg.Attach.Name = name
		seg.Attach.Size = int64(len(data))
		seg.Data["downloaded"] = "true"
		seg.Data["mime"] = mime
		if dir := strings.TrimSpace(r.cfg.MediaDir.String()); dir != "" {
			fileName := safeFileComponent(ev.MessageID) + "_" + safeFileComponent(fmt.Sprintf("%d", i)) + "_" + name
			if len(fileName) > 140 {
				fileName = fileName[:80] + "_" + fileDigest(name) + filepath.Ext(name)
			}
			path := filepath.Join(dir, fileName)
			if err := writePrivateMediaFile(path, data); err != nil {
				r.logf("warn", "save inbound media failed: %v", err)
			} else {
				seg.Data["file"] = path
				seg.Attach.File = path
			}
		}
	}
}

func fileDigest(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])[:8]
}

func resolveMediaRefAgainstBase(cdnBase, ref string) string {
	lower := strings.ToLower(strings.TrimSpace(ref))
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return ref
	}
	return strings.TrimRight(cdnBase, "/") + "/" + strings.TrimLeft(ref, "/")
}
