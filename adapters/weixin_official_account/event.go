package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

func convertOfficialMessage(cfg InstanceConfig, msg officialMessageXML, now time.Time) *EventPayload {
	from := strings.TrimSpace(msg.FromUserName)
	if from == "" || from == cfg.AppID.String() {
		return nil
	}
	msgType := strings.ToLower(strings.TrimSpace(msg.MsgType))
	if msgType == "event" {
		return nil
	}
	segments := make([]Segment, 0, 2)
	var text string
	switch msgType {
	case "text":
		text = msg.Content
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
	case "image":
		text = "[图片]"
		seg := Segment{Type: "image", Data: map[string]string{"url": msg.PicURL, "id": msg.MediaID, "media_id": msg.MediaID}}
		if msg.PicURL != "" {
			seg.Attach = &Attachment{ID: msg.MediaID, URL: msg.PicURL}
		}
		segments = append(segments, seg)
	case "voice":
		if strings.TrimSpace(msg.Recognition) != "" {
			text = strings.TrimSpace(msg.Recognition)
		} else {
			text = "[语音]"
		}
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text, "media_id": msg.MediaID, "kind": "voice"}})
	case "video", "shortvideo":
		text = "[视频]"
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text, "media_id": msg.MediaID, "kind": "video"}})
	case "location":
		text = "[位置]"
		if msg.Label != "" {
			text += " " + msg.Label
		}
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text, "lat": msg.Latitude, "lng": msg.Longitude}})
	case "link":
		text = "[链接]"
		if msg.Title != "" {
			text += " " + msg.Title
		}
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text, "url": msg.URL}})
	default:
		if msgType == "" {
			msgType = "unknown"
		}
		text = "[" + msgType + "]"
		segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
	}
	messageID := strings.TrimSpace(msg.MsgID)
	if messageID == "" {
		messageID = strings.TrimSpace(msg.MsgDataID)
	}
	if messageID == "" {
		messageID = fmt.Sprintf("wxoa-%s-%d", from, now.UnixNano())
	}
	ts := int64(0)
	if raw := strings.TrimSpace(msg.CreateTime); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			ts = n
		}
	}
	if ts <= 0 {
		ts = now.Unix()
	}
	return &EventPayload{
		Kind:        "message",
		Type:        "message.private",
		Adapter:     adapterName,
		BotID:       cfg.Name.String(),
		Time:        ts,
		MessageType: "private",
		UserID:      from,
		MessageID:   messageID,
		Text:        text,
		RawMessage:  text,
		Sender: SenderInfo{
			UserID:   from,
			Nickname: from,
		},
		Message: &Message{Segments: segments, Raw: text},
	}
}
