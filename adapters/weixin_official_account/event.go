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
	nowUnix := now.Unix()
	createTime := int64(0)
	if raw := strings.TrimSpace(msg.CreateTime); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			createTime = n
		}
	}
	if createTime <= 0 {
		createTime = nowUnix
	}
	if msgType == "event" {
		return convertOfficialEvent(cfg, msg, from, createTime, now)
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
	ts := createTime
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

// convertOfficialEvent converts subscribe/unsubscribe/CLICK/SCAN/LOCATION and
// other official-account event pushes into notice events. The raw event name is
// preserved in notice_type; EventKey goes to sub_type and comment.
func convertOfficialEvent(cfg InstanceConfig, msg officialMessageXML, from string, createTime int64, now time.Time) *EventPayload {
	event := strings.TrimSpace(msg.Event)
	if event == "" {
		event = "unknown"
	}
	lower := strings.ToLower(event)
	text := "[" + lower + "事件]"
	detail := strings.TrimSpace(msg.EventKey)
	if lower == "location" && (msg.Label != "" || msg.Latitude != "" || msg.Longitude != "") {
		text = "[位置]"
		if msg.Label != "" {
			text += " " + msg.Label
		}
		detail = strings.TrimSpace(msg.Latitude + "," + msg.Longitude)
	}
	segments := []Segment{{
		Type: "text",
		Data: map[string]string{
			"text":      text,
			"event":     event,
			"event_key": msg.EventKey,
			"ticket":    msg.Ticket,
			"lat":       msg.Latitude,
			"lng":       msg.Longitude,
			"label":     msg.Label,
			"kind":      "event",
		},
	}}
	messageID := fmt.Sprintf("wxoa-event-%s-%s-%d", from, lower, createTime)
	if msg.MsgID != "" {
		messageID = msg.MsgID
	}
	subType := ""
	if msg.EventKey != "" {
		subType = msg.EventKey
	} else if msg.Ticket != "" {
		subType = msg.Ticket
	}
	sender := SenderInfo{UserID: from, Nickname: from}
	ev := &EventPayload{
		Kind:        "notice",
		Type:        "notice." + lower,
		Adapter:     adapterName,
		BotID:       cfg.Name.String(),
		Time:        createTime,
		MessageType: "private",
		SubType:     subType,
		UserID:      from,
		MessageID:   messageID,
		Text:        text,
		RawMessage:  text,
		Sender:      sender,
		Message:     &Message{Segments: segments, Raw: text},
		NoticeType:  lower,
		Comment:     detail,
		Flag:        msg.Ticket,
	}
	// Unused variable guard is avoided by using now in the fallback MessageID.
	_ = now
	return ev
}
