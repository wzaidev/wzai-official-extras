package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func mediaAESKey(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, errors.New("empty aeskey")
	}
	if isHex(s) && (len(s) == 32 || len(s) == 64) {
		return hex.DecodeString(s)
	}
	padded := padBase64(s)
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(strings.TrimRight(padded, "=")); err == nil && (len(b) == 16 || len(b) == 32) {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(padded); err == nil && (len(b) == 16 || len(b) == 32) {
		return b, nil
	}
	return nil, errors.New("unsupported aeskey encoding")
}

func isHex(s string) bool {
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func decryptAIMediaPayload(ciphertext []byte, aeskey string) ([]byte, error) {
	key, err := mediaAESKey(aeskey)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("ciphertext is not a multiple of the AES block size")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, key[:aes.BlockSize]).CryptBlocks(plain, ciphertext)
	blockSize := 16
	if len(key) == 32 {
		blockSize = 32
	}
	if out, err := pkcs7Unpad(plain, blockSize); err == nil {
		return out, nil
	}
	return pkcs7Unpad(plain, 32)
}

func (r *aiRuntime) attachInboundMedia(ev *EventPayload) {
	if ev == nil || ev.Message == nil {
		return
	}
	for i := range ev.Message.Segments {
		seg := &ev.Message.Segments[i]
		if seg.Type != "image" && seg.Type != "file" && seg.Type != "voice" && seg.Type != "video" {
			continue
		}
		ref := strings.TrimSpace(seg.Data["url"])
		if ref == "" && seg.Attach != nil {
			ref = strings.TrimSpace(seg.Attach.URL)
		}
		if ref == "" {
			continue
		}
		u, err := url.Parse(ref)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			continue
		}
		resp, err := r.client.Get(ref)
		if err != nil {
			r.logf("warn", "download inbound media failed: %v", err)
			continue
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxMediaBytes+1))
		resp.Body.Close()
		if readErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 || int64(len(raw)) > maxMediaBytes {
			r.logf("warn", "download inbound media failed: status=%d", resp.StatusCode)
			continue
		}
		data := raw
		if aeskey := strings.TrimSpace(seg.Data["aeskey"]); aeskey != "" {
			dec, err := decryptAIMediaPayload(raw, aeskey)
			if err != nil {
				r.logf("warn", "decrypt inbound media failed: %v", err)
				continue
			}
			data = dec
		}
		name := firstNonEmptyStr(seg.Data["name"], seg.Attach.Name, filepathBase(ref))
		if name == "" {
			name = seg.Type
		}
		mime := resp.Header.Get("Content-Type")
		if seg.Attach == nil {
			seg.Attach = &Attachment{}
		}
		seg.Attach.Data = data
		seg.Attach.Mime = mime
		seg.Attach.Name = name
		seg.Attach.Size = int64(len(data))
		seg.Data["downloaded"] = "true"
	}
}

func filepathBase(ref string) string {
	if i := strings.IndexAny(ref, "?#"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndexByte(ref, '/'); i >= 0 && i+1 < len(ref) {
		return ref[i+1:]
	}
	return ""
}

// writeWebhookPassiveReply returns an encrypted JSON stream response.
func (r *aiRuntime) writeWebhookPassiveReply(w http.ResponseWriter, payload map[string]any, text string) bool {
	streamID := strings.TrimSpace(getStr(payload, "reqid", "req_id", "msgid"))
	if streamID == "" {
		streamID = "stream_" + randAlnum(12)
	}
	body := map[string]any{
		"msgtype": "stream",
		"stream": map[string]any{
			"id":      streamID,
			"finish":  true,
			"content": text,
		},
	}
	plain, err := json.Marshal(body)
	if err != nil {
		return false
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := randAlnum(16)
	enc, sig, err := encryptAIEnvelope(plain, r.cfg.Token.String(), ts, nonce, r.key)
	if err != nil {
		r.logf("warn", "encrypt passive reply failed: %v", err)
		return false
	}
	resp := map[string]any{
		"encrypt":       enc,
		"msgsignature":  sig,
		"msg_signature": sig,
		"timestamp":     ts,
		"nonce":         nonce,
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		return false
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(raw)
	return true
}

func (r *aiRuntime) webhookUploadURL() (string, error) {
	raw := strings.TrimSpace(r.cfg.MsgPushWebhookURL.String())
	if raw == "" {
		return "", errors.New("wecom_ai_bot: msg_push_webhook_url is not configured")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(u.Path, "/send") {
		u.Path = strings.TrimSuffix(u.Path, "/send") + "/upload_media"
	} else {
		return "", errors.New("wecom_ai_bot: msg_push_webhook_url must end with /send")
	}
	return u.String(), nil
}

func (r *aiRuntime) webhookUploadMedia(mediaType, filename string, data []byte) (string, error) {
	if len(data) > maxMediaBytes {
		return "", errors.New("media too large")
	}
	endpoint, err := r.webhookUploadURL()
	if err != nil {
		return "", err
	}
	if filename == "" {
		filename = "media.bin"
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("media", filename)
	if err != nil {
		return "", err
	}
	if _, err := part.Write(data); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := r.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("wecom_ai_bot webhook upload failed: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("wecom_ai_bot webhook upload HTTP %d", resp.StatusCode)
	}
	var result struct {
		Errcode int    `json:"errcode"`
		Errmsg  string `json:"errmsg"`
		MediaID string `json:"media_id"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", fmt.Errorf("wecom_ai_bot webhook upload bad response: %w", err)
	}
	if result.Errcode != 0 {
		return "", fmt.Errorf("wecom_ai_bot webhook upload error: errcode=%d errmsg=%s", result.Errcode, result.Errmsg)
	}
	if result.MediaID == "" {
		return "", errors.New("wecom_ai_bot webhook upload missing media_id")
	}
	return result.MediaID, nil
}
