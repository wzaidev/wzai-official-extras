package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const maxWebhookBodyBytes = 1 << 20 // 1 MiB

func writeJSONResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// verifyLarkSignature checks X-Lark-Signature:
// sha256(timestamp + nonce + encrypt_key + body).
func verifyLarkSignature(encryptKey, timestamp, nonce, signature string, body []byte) bool {
	if encryptKey == "" || timestamp == "" || nonce == "" || signature == "" {
		return false
	}
	h := sha256.New()
	h.Write([]byte(timestamp))
	h.Write([]byte(nonce))
	h.Write([]byte(encryptKey))
	h.Write(body)
	expected := hex.EncodeToString(h.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(strings.TrimSpace(signature))), []byte(expected)) == 1
}

// decryptLarkEvent implements Feishu/Lark AES-256-CBC event decryption:
// key = sha256(encrypt_key), iv = first 16 bytes, PKCS#7 padding.
func decryptLarkEvent(encryptKey, encrypted string) ([]byte, error) {
	if encryptKey == "" {
		return nil, errors.New("lark: encrypt_key is not configured")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encrypted))
	if err != nil {
		return nil, fmt.Errorf("lark: decode encrypted event: %w", err)
	}
	if len(raw) < aes.BlockSize*2 || (len(raw)-aes.BlockSize)%aes.BlockSize != 0 {
		return nil, errors.New("lark: encrypted event has invalid length")
	}
	key := sha256.Sum256([]byte(encryptKey))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, fmt.Errorf("lark: init AES cipher: %w", err)
	}
	iv := raw[:aes.BlockSize]
	ciphertext := raw[aes.BlockSize:]
	plain := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plain, ciphertext)
	pad := int(plain[len(plain)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(plain) {
		return nil, errors.New("lark: invalid padding")
	}
	for _, b := range plain[len(plain)-pad:] {
		if int(b) != pad {
			return nil, errors.New("lark: invalid padding")
		}
	}
	return plain[:len(plain)-pad], nil
}

func (in *larkInstance) isDuplicate(eventID string, now time.Time) bool {
	in.dedupMu.Lock()
	defer in.dedupMu.Unlock()
	if in.seen == nil {
		in.seen = map[string]time.Time{}
	}
	for k, ts := range in.seen {
		if now.Sub(ts) > 30*time.Minute {
			delete(in.seen, k)
		}
	}
	if _, ok := in.seen[eventID]; ok {
		return true
	}
	in.seen[eventID] = now
	return false
}

// handleWebhook handles Feishu/Lark event callbacks. When encrypt_key is set,
// requests must carry a valid X-Lark-Signature and encrypted payloads are
// decrypted with AES-256-CBC. Verification token is checked when configured.
func (in *larkInstance) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONResponse(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	limited := http.MaxBytesReader(w, r.Body, maxWebhookBodyBytes)
	body, err := io.ReadAll(limited)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeJSONResponse(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Request body too large"})
			return
		}
		writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "Failed to read body"})
		return
	}
	var bodyMap map[string]any
	if err := json.Unmarshal(body, &bodyMap); err != nil || bodyMap == nil {
		writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	eventData := bodyMap
	if in.cfg.EncryptKey != "" {
		timestamp := r.Header.Get("X-Lark-Request-Timestamp")
		nonce := r.Header.Get("X-Lark-Request-Nonce")
		signature := r.Header.Get("X-Lark-Signature")
		if !verifyLarkSignature(in.cfg.EncryptKey, timestamp, nonce, signature, body) {
			writeJSONResponse(w, http.StatusUnauthorized, map[string]string{"error": "Invalid signature"})
			return
		}
		if enc, ok := bodyMap["encrypt"]; ok {
			encStr, ok := enc.(string)
			if !ok || encStr == "" {
				writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "Invalid encrypted event"})
				return
			}
			plain, err := decryptLarkEvent(in.cfg.EncryptKey, encStr)
			if err != nil {
				writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "Decryption failed"})
				return
			}
			var decrypted map[string]any
			if err := json.Unmarshal(plain, &decrypted); err != nil || decrypted == nil {
				writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "Decryption failed"})
				return
			}
			eventData = decrypted
		}
	} else if _, ok := bodyMap["encrypt"]; ok {
		writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "Encryption key not configured"})
		return
	}

	header := asMap(eventData["header"])
	if in.cfg.VerificationToken != "" {
		token := strVal(eventData, "token")
		if header != nil {
			if _, ok := header["token"]; ok {
				token = strVal(header, "token")
			}
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(in.cfg.VerificationToken)) != 1 {
			writeJSONResponse(w, http.StatusUnauthorized, map[string]string{"error": "Invalid verification token"})
			return
		}
	}

	if strVal(eventData, "type") == "url_verification" || strVal(header, "event_type") == "url_verification" {
		writeJSONResponse(w, http.StatusOK, map[string]string{"challenge": strVal(eventData, "challenge")})
		return
	}

	in.processEventPayload(in.owner, eventData, "")
	writeJSONResponse(w, http.StatusOK, map[string]any{})
}

// processEventPayload converts one v2 event/card callback payload and emits it
// to the host. It is shared by the webhook handler and the WebSocket client.
func (in *larkInstance) processEventPayload(a *pluginAdapter, payload map[string]any, fallbackEventID string) {
	if payload == nil || a == nil {
		return
	}
	header := asMap(payload["header"])
	eventID := firstNonEmpty(strVal(header, "event_id"), fallbackEventID)
	if eventID != "" && in.isDuplicate(eventID, time.Now()) {
		return
	}
	_, _, botOpenID := in.status()
	ev, ok := convertLarkEvent(payload, in.botID, botOpenID, time.Now().Unix())
	if !ok || ev == nil {
		ev, ok = convertLarkCardAction(payload, in.botID, time.Now().Unix())
	}
	if !ok || ev == nil {
		return
	}
	if ev.EventID == "" {
		ev.EventID = eventID
	}
	if ev.Kind == "message" && ev.MessageType == "private" {
		// Remember the p2p chat_id so a rejected open_id send can fall back.
		event := asMap(payload["event"])
		message := asMap(event["message"])
		if message != nil {
			if chatID := strVal(message, "chat_id"); chatID != "" && ev.UserID != "" {
				in.client.rememberPrivateChat(ev.UserID, chatID)
			}
		}
	}
	if ev.Kind == "message" && ev.UserID != "" {
		if in.cfg.enrichUserNames() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			if name, err := in.client.getUserName(ctx, ev.UserID, false); err == nil && name != "" {
				ev.Sender.Nickname = name
			}
			cancel()
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		in.client.enrichInboundMedia(ctx, ev)
		cancel()
	}
	a.emitEvent(*ev)
}

func (in *larkInstance) serve(a *pluginAdapter) {
	defer in.wg.Done()
	err := in.server.Serve(in.listener)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		a.emitLog(fmt.Sprintf("lark[%s]: server error: %v", in.cfg.Name, err))
	}
}

// loginLoop fetches tenant_access_token and bot info in the background.
func (in *larkInstance) loginLoop(a *pluginAdapter, ctxDone <-chan struct{}) {
	defer in.wg.Done()
	delay := 5 * time.Second
	for {
		ctx, cancel := contextWithCancel(ctxDone)
		err := func() error {
			if _, err := in.client.getToken(ctx, true); err != nil {
				return err
			}
			name, openID, err := in.client.getBotInfo(ctx)
			if err != nil {
				return err
			}
			in.setIdentity(openID, firstNonEmpty(name, in.cfg.Name))
			return nil
		}()
		cancel()
		if err == nil {
			return
		}
		if ctxDoneClosed(ctxDone) {
			return
		}
		a.emitLog(fmt.Sprintf("lark[%s]: login pending: %v", in.cfg.Name, err))
		timer := time.NewTimer(delay)
		select {
		case <-ctxDone:
			timer.Stop()
			return
		case <-timer.C:
		}
		if delay < 60*time.Second {
			delay *= 2
			if delay > 60*time.Second {
				delay = 60 * time.Second
			}
		}
	}
}
