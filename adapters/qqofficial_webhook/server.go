package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const maxWebhookBodyBytes = 1 << 20 // 1 MiB

var (
	qqValidationEventTSRe  = regexp.MustCompile(`^[0-9]{1,16}$`)
	qqValidationPlainToken = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// qqWebhookKey derives the Ed25519 key from the app secret exactly like
// AstrBot's qo_webhook_server._build_ed25519_seed.
func qqWebhookKey(secret string) (ed25519.PrivateKey, error) {
	if secret == "" {
		return nil, errors.New("qqofficial_webhook: app_secret is empty")
	}
	seed := []byte(secret)
	if len(seed) < 32 {
		buf := make([]byte, 32)
		for i := range buf {
			buf[i] = seed[i%len(seed)]
		}
		seed = buf
	} else {
		seed = seed[:32]
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func signQQWebhook(secret, timestamp string, payload []byte) (string, error) {
	key, err := qqWebhookKey(secret)
	if err != nil {
		return "", err
	}
	msg := make([]byte, 0, len(timestamp)+len(payload))
	msg = append(msg, timestamp...)
	msg = append(msg, payload...)
	return hex.EncodeToString(ed25519.Sign(key, msg)), nil
}

func verifyQQWebhookSignature(secret, timestamp, signature string, body []byte) bool {
	if secret == "" || timestamp == "" || signature == "" {
		return false
	}
	sig, err := hex.DecodeString(strings.TrimSpace(signature))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	// AstrBot rejects non-canonical signature top bits (libsodium strictness).
	if sig[63]&224 != 0 {
		return false
	}
	key, err := qqWebhookKey(secret)
	if err != nil {
		return false
	}
	msg := make([]byte, 0, len(timestamp)+len(body))
	msg = append(msg, timestamp...)
	msg = append(msg, body...)
	return ed25519.Verify(key.Public().(ed25519.PublicKey), msg, sig)
}

type webhookValidationData struct {
	EventTS    string `json:"event_ts"`
	PlainToken string `json:"plain_token"`
}

func writeJSONResponse(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// handleWebhook is the HTTP handler for one instance. It enforces the body
// limit, op=13 challenge validation, Ed25519 signature verification for
// regular events, dedup, and converts QQ dispatch events into adapter events.
func (in *webhookInstance) handleWebhook(w http.ResponseWriter, r *http.Request) {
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
	var env struct {
		Op int             `json:"op"`
		ID string          `json:"id"`
		T  string          `json:"t"`
		D  json.RawMessage `json:"d"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "Invalid JSON"})
		return
	}

	if env.Op == 13 {
		var data webhookValidationData
		if err := json.Unmarshal(env.D, &data); err != nil ||
			!qqValidationEventTSRe.MatchString(data.EventTS) ||
			!qqValidationPlainToken.MatchString(data.PlainToken) {
			writeJSONResponse(w, http.StatusBadRequest, map[string]string{"error": "Invalid validation payload"})
			return
		}
		sig, err := signQQWebhook(in.cfg.AppSecret, data.EventTS, []byte(data.PlainToken))
		if err != nil {
			writeJSONResponse(w, http.StatusInternalServerError, map[string]string{"error": "Signature failed"})
			return
		}
		writeJSONResponse(w, http.StatusOK, map[string]string{
			"plain_token": data.PlainToken,
			"signature":   sig,
		})
		return
	}

	timestamp := r.Header.Get("X-Signature-Timestamp")
	signature := r.Header.Get("X-Signature-Ed25519")
	now := time.Now()
	if !verifyQQWebhookSignature(in.cfg.AppSecret, timestamp, signature, body) {
		writeJSONResponse(w, http.StatusUnauthorized, map[string]string{"error": "Invalid signature"})
		return
	}
	tsSec, err := strconv.ParseInt(strings.TrimSpace(timestamp), 10, 64)
	window := in.cfg.replayWindowSeconds()
	if window > 0 {
		if err == nil && tsSec <= 0 {
			err = errors.New("non-positive timestamp")
		}
		if err != nil {
			writeJSONResponse(w, http.StatusUnauthorized, map[string]string{"error": "Invalid signature timestamp"})
			return
		}
		diff := now.Unix() - tsSec
		if diff < 0 {
			diff = -diff
		}
		if diff > window {
			writeJSONResponse(w, http.StatusUnauthorized, map[string]string{"error": "Signature timestamp outside replay window"})
			return
		}
	}
	sigKey := "sig:" + strings.ToLower(strings.TrimSpace(signature))
	if in.isDuplicate(sigKey, now) {
		writeJSONResponse(w, http.StatusOK, map[string]int{"opcode": 12})
		return
	}
	dedupKey := env.ID
	if dedupKey != "" && in.isDuplicate("id:"+dedupKey, now) {
		writeJSONResponse(w, http.StatusOK, map[string]int{"opcode": 12})
		return
	}

	if env.T != "" && env.Op == 0 {
		_, _, selfID := in.status()
		nowUnix := now.Unix()
		if strings.EqualFold(env.T, "INTERACTION_CREATE") {
			if ev, scene, ok := convertQQInteraction(env.D, selfID, in.botID, nowUnix); ok && ev != nil {
				if env.ID != "" {
					ev.EventID = env.ID
				}
				if scene != "" && ev.GroupID != "" {
					in.client.setScene(ev.GroupID, scene)
				}
				in.owner.emitEvent(*ev)
			}
		} else if ev, scene, ok := convertQQEvent(strings.ToUpper(env.T), env.D, selfID, in.botID, nowUnix); ok && ev != nil {
			if env.ID != "" {
				ev.EventID = env.ID
			}
			if scene != "" && ev.GroupID != "" {
				in.client.setScene(ev.GroupID, scene)
			}
			if ev.Kind == "message" && strings.TrimSpace(ev.Sender.Nickname) == "" && ev.UserID != "" {
				ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
				if profile, err := in.client.getUserProfile(ctx, ev.UserID, false); err == nil {
					ev.Sender.Nickname = profile.Nickname
					if strings.TrimSpace(ev.Sender.Role) == "" {
						ev.Sender.Role = profile.Role
					}
				}
				cancel()
			}
			in.owner.emitEvent(*ev)
		}
	}
	writeJSONResponse(w, http.StatusOK, map[string]int{"opcode": 12})
}

func (in *webhookInstance) isDuplicate(eventID string, now time.Time) bool {
	in.dedupMu.Lock()
	defer in.dedupMu.Unlock()
	if in.seen == nil {
		in.seen = map[string]time.Time{}
	}
	ttl := time.Duration(in.cfg.replayWindowSeconds()) * time.Second
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	for k, ts := range in.seen {
		if now.Sub(ts) > ttl {
			delete(in.seen, k)
		}
	}
	if _, ok := in.seen[eventID]; ok {
		return true
	}
	in.seen[eventID] = now
	return false
}

func (in *webhookInstance) serve(a *pluginAdapter) {
	defer in.wg.Done()
	err := in.server.Serve(in.listener)
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		a.emitLog(fmt.Sprintf("qqofficial_webhook[%s]: server error: %v", in.cfg.Name, err))
	}
}

// loginLoop fetches the access token and /users/@me identity in the
// background. The webhook listener works independently of this loop.
func (in *webhookInstance) loginLoop(a *pluginAdapter, ctxDone <-chan struct{}) {
	defer in.wg.Done()
	delay := 5 * time.Second
	for {
		ctx, cancel := contextWithCancel(ctxDone)
		err := func() error {
			if _, err := in.client.getToken(ctx, true); err != nil {
				return err
			}
			id, username, err := in.client.getMe(ctx)
			if err != nil {
				return err
			}
			in.setOnline(true, id, firstNonEmpty(username, in.cfg.Name))
			return nil
		}()
		cancel()
		if err == nil {
			return
		}
		if ctxDoneClosed(ctxDone) {
			return
		}
		a.emitLog(fmt.Sprintf("qqofficial_webhook[%s]: login pending: %v", in.cfg.Name, err))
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
