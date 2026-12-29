package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type streamFrame struct {
	SpecVersion string            `json:"specVersion,omitempty"`
	Type        string            `json:"type,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	Data        json.RawMessage   `json:"data,omitempty"`
	Code        int               `json:"code,omitempty"`
	Message     string            `json:"message,omitempty"`
}

func decodeFrameData(raw json.RawMessage) []byte {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return []byte(s)
		}
		return nil
	}
	return []byte(trimmed)
}

func (in *dingtalkInstance) sendAck(messageID, data string) error {
	ack := map[string]any{
		"code": 200,
		"headers": map[string]string{
			"contentType": "application/json",
			"messageId":   messageID,
		},
		"message": "OK",
		"data":    data,
	}
	return in.writeJSON(ack)
}

// handleFrame processes one DingTalk Stream frame and acknowledges it.
// It returns disconnect=true when the server asked the client to reconnect.
func (in *dingtalkInstance) handleFrame(a *pluginAdapter, frame streamFrame) (bool, error) {
	topic := frame.Headers["topic"]
	messageID := frame.Headers["messageId"]

	if frame.Type == "SYSTEM" {
		switch topic {
		case "ping":
			if err := in.sendAck(messageID, "{}"); err != nil {
				return false, err
			}
			return false, nil
		case "disconnect", "kickout":
			return true, errors.New("stream connection requested disconnect")
		default:
			if messageID != "" {
				if err := in.sendAck(messageID, "{}"); err != nil {
					return false, err
				}
			}
			return false, nil
		}
	}

	if strings.EqualFold(frame.Type, "EVENT") {
		data := decodeFrameData(frame.Data)
		headerEventID := firstNonEmpty(frame.Headers["eventId"], frame.Headers["event_id"])
		if ev := convertDingtalkEvent(topic, data, in.botID, headerEventID, time.Now().Unix()); ev != nil {
			a.emitEvent(*ev)
		}
		if messageID != "" {
			if err := in.sendAck(messageID, "{}"); err != nil {
				return false, err
			}
		}
		return false, nil
	}

	switch {
	case topic == dingtalkBotTopic:
		data := decodeFrameData(frame.Data)
		if len(data) > 0 {
			now := time.Now().Unix()
			if ev, staffID, ok := convertDingtalkMessage(data, in.botID, in.cfg.ClientID, now); ok && ev != nil {
				if staffID != "" {
					in.client.rememberStaff(ev.UserID, staffID)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				in.client.enrichInboundMedia(ctx, ev, in.cfg.mediaMaxBytes(), in.cfg.downloadInboundMedia())
				cancel()
				a.emitEvent(*ev)
			}
		}
		if err := in.sendAck(messageID, `{"response":null}`); err != nil {
			return false, err
		}
	case topic == dingtalkCardTopic || strings.Contains(topic, "/card/instances/callback"):
		data := decodeFrameData(frame.Data)
		if len(data) > 0 {
			if ev, staffID, ok := convertDingtalkCardEvent(data, in.botID, time.Now().Unix()); ok && ev != nil {
				if staffID != "" {
					in.client.rememberStaff(ev.UserID, staffID)
				}
				a.emitEvent(*ev)
			}
		}
		if err := in.sendAck(messageID, `{"response":null}`); err != nil {
			return false, err
		}
	default:
		if messageID != "" {
			if err := in.sendAck(messageID, "{}"); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

func (in *dingtalkInstance) connectOnce(a *pluginAdapter, ctx context.Context) (bool, error) {
	endpoint, ticket, err := in.client.openStream(ctx)
	if err != nil {
		return false, err
	}
	wsURL, err := appendTicket(endpoint, ticket)
	if err != nil {
		return false, fmt.Errorf("%s: bad stream endpoint: %w", adapterName, err)
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, 15*time.Second)
	ws, _, err := websocket.DefaultDialer.DialContext(dialCtx, wsURL, nil)
	cancelDial()
	if err != nil {
		return false, fmt.Errorf("stream connect failed: %w", err)
	}
	ws.SetReadLimit(4 << 20)
	in.writeMu.Lock()
	in.ws = ws
	in.writeMu.Unlock()

	connected := false
	defer func() {
		in.closeWS()
		if connected {
			in.setOnline(false, "", "")
			a.emitBotDisconnected(in.botID, "connection closed")
		}
	}()

	connected = true
	nickname := firstNonEmpty(in.cfg.BotID, in.cfg.Name, in.cfg.ClientID)
	in.setOnline(true, strings.TrimSpace(in.cfg.ClientID), nickname)
	a.emitBotConnected(in.botID, nickname)

	for {
		_, raw, err := ws.ReadMessage()
		if err != nil {
			if ctx.Err() != nil {
				return connected, nil
			}
			return connected, fmt.Errorf("stream read failed: %w", err)
		}
		var frame streamFrame
		if err := json.Unmarshal(raw, &frame); err != nil {
			continue
		}
		disconnect, err := in.handleFrame(a, frame)
		if err != nil {
			return connected, err
		}
		if disconnect {
			return connected, errors.New("stream connection closed by server")
		}
	}
}
