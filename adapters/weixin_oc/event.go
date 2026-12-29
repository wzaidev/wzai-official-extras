package main

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{}
}

func toStrAny(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

func getStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if s := toStrAny(v); s != "" {
				return s
			}
		}
	}
	return ""
}

func getInt64(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case string:
			if n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64); err == nil {
				return n
			}
		case json.Number:
			if n, err := x.Int64(); err == nil {
				return n
			}
		case float64:
			return int64(x)
		case int64:
			return x
		case int:
			return int64(x)
		}
	}
	return 0
}

func messageTextFromItems(itemList []any, includeRefText bool) string {
	if len(itemList) == 0 {
		return ""
	}
	var parts []string
	for _, raw := range itemList {
		item := asMap(raw)
		itemType := getInt64(item, "type")
		switch itemType {
		case 1:
			if text := strings.TrimSpace(getStr(asMap(item["text_item"]), "text")); text != "" {
				parts = append(parts, text)
			}
		case 2:
			parts = append(parts, "[图片]")
		case 3:
			if voiceText := strings.TrimSpace(getStr(asMap(item["voice_item"]), "text")); voiceText != "" {
				parts = append(parts, voiceText)
			} else {
				parts = append(parts, "[语音]")
			}
		case 4:
			parts = append(parts, "[文件]")
		case 5:
			parts = append(parts, "[视频]")
		default:
			if includeRefText {
				if ref := asMap(item["ref_msg"]); len(ref) > 0 {
					if refItem := asMap(ref["message_item"]); len(refItem) > 0 {
						if refText := messageTextFromItems([]any{refItem}, true); refText != "" {
							parts = append(parts, "[回复:"+refText+"]")
						}
					}
				}
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

// convertWeixinOCEvent converts one iLink getupdates message into a host
// EventPayload.
func convertWeixinOCEvent(cfg InstanceConfig, msg map[string]any, now time.Time) *EventPayload {
	fromUser := strings.TrimSpace(getStr(msg, "from_user_id"))
	if fromUser == "" {
		return nil
	}
	if cfg.AccountID != "" && fromUser == cfg.AccountID.String() {
		return nil
	}
	messageType := "private"
	groupID := ""
	if strings.EqualFold(getStr(msg, "chattype", "chat_type"), "group") {
		messageType = "group"
	}
	if gid := strings.TrimSpace(getStr(msg, "group_id", "chat_id", "room_id")); gid != "" {
		groupID = gid
		messageType = "group"
	}
	items, _ := msg["item_list"].([]any)
	segments := make([]Segment, 0, len(items)+1)
	textParts := make([]string, 0, len(items))
	quoteID := ""

	// A reply reference is attached to an item via ref_msg; mirror AstrBot by
	// prepending one reply segment.
	for _, raw := range items {
		item := asMap(raw)
		ref := asMap(item["ref_msg"])
		if len(ref) == 0 {
			continue
		}
		refItem := asMap(ref["message_item"])
		if len(refItem) == 0 {
			continue
		}
		quotedText := messageTextFromItems([]any{refItem}, false)
		replyID := getStr(refItem, "message_id", "msg_id")
		if replyID == "" {
			replyID = fmt.Sprintf("weixin_oc_ref_%d", getInt64(refItem, "create_time_ms"))
		}
		quoteID = replyID
		segments = append(segments, Segment{Type: "reply", Data: map[string]string{
			"id":      replyID,
			"text":    quotedText,
			"user_id": getStr(refItem, "from_user_id"),
		}})
		break
	}

	for _, raw := range items {
		item := asMap(raw)
		itemType := getInt64(item, "type")
		switch itemType {
		case 1:
			if text := strings.TrimSpace(getStr(asMap(item["text_item"]), "text")); text != "" {
				textParts = append(textParts, text)
				segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": text}})
			}
		case 2:
			imageItem := asMap(item["image_item"])
			media := asMap(imageItem["media"])
			encrypted := strings.TrimSpace(getStr(media, "encrypt_query_param"))
			aesKeyValue := strings.TrimSpace(getStr(media, "aes_key"))
			if h := strings.TrimSpace(getStr(imageItem, "aeskey")); h != "" {
				if keyBytes, err := hex.DecodeString(h); err == nil {
					aesKeyValue = base64.StdEncoding.EncodeToString(keyBytes)
				}
			}
			seg := Segment{Type: "image", Data: map[string]string{
				"encrypt_query_param": encrypted,
				"aes_key":             aesKeyValue,
				"downloaded":          "false",
			}}
			if encrypted != "" {
				seg.Data["url"] = buildCDNDownloadURL(cfg.CDNBaseURL.String(), encrypted)
				seg.Attach = &Attachment{URL: seg.Data["url"], Name: "image"}
			}
			segments = append(segments, seg)
			textParts = append(textParts, "[图片]")
		case 3:
			voiceItem := asMap(item["voice_item"])
			label := strings.TrimSpace(getStr(voiceItem, "text"))
			if label == "" {
				label = "[语音]"
			}
			textParts = append(textParts, label)
			seg := mediaSegment(cfg, "voice", asMap(voiceItem["media"]), getStr(voiceItem, "aeskey"), "")
			seg.Data["text"] = label
			seg.Data["kind"] = "voice"
			segments = append(segments, seg)
		case 4:
			fileItem := asMap(item["file_item"])
			name := strings.TrimSpace(getStr(fileItem, "file_name"))
			label := "[文件]"
			textParts = append(textParts, label)
			seg := mediaSegment(cfg, "file", asMap(fileItem["media"]), getStr(fileItem, "aeskey"), name)
			seg.Data["name"] = name
			seg.Data["len"] = getStr(fileItem, "len", "size")
			segments = append(segments, seg)
		case 5:
			label := "[视频]"
			textParts = append(textParts, label)
			seg := mediaSegment(cfg, "video", asMap(item["video_item"]), getStr(item, "aeskey"), "")
			seg.Data["kind"] = "video"
			segments = append(segments, seg)
		}
	}

	text := strings.Join(textParts, "\n")
	rawText := text
	if rawText == "" {
		rawText = "[消息]"
		if len(segments) == 0 {
			segments = append(segments, Segment{Type: "text", Data: map[string]string{"text": rawText}})
		}
	}
	messageID := strings.TrimSpace(getStr(msg, "message_id", "msg_id"))
	if messageID == "" {
		messageID = fmt.Sprintf("weixin_oc-%s-%d", fromUser, now.UnixNano())
	}
	ts := getInt64(msg, "create_time_ms", "create_time")
	if ts <= 0 {
		ts = now.Unix()
	} else if ts > 1_000_000_000_000 {
		ts /= 1000
	}
	return &EventPayload{
		Kind:        "message",
		Type:        "message." + messageType,
		Adapter:     adapterName,
		BotID:       cfg.Name.String(),
		Time:        ts,
		MessageType: messageType,
		GroupID:     groupID,
		UserID:      fromUser,
		MessageID:   messageID,
		Text:        text,
		RawMessage:  rawText,
		Sender: SenderInfo{
			UserID:   fromUser,
			Nickname: fromUser,
		},
		Message: &Message{Segments: segments, Raw: rawText},
		QuoteID: quoteID,
	}
}

func mediaSegment(cfg InstanceConfig, segType string, media map[string]any, itemAESKey, name string) Segment {
	encrypted := strings.TrimSpace(getStr(media, "encrypt_query_param"))
	aesKeyValue := strings.TrimSpace(getStr(media, "aes_key"))
	if h := strings.TrimSpace(itemAESKey); h != "" {
		if keyBytes, err := hex.DecodeString(h); err == nil && len(keyBytes) == 16 {
			aesKeyValue = base64.StdEncoding.EncodeToString(keyBytes)
		}
	}
	data := map[string]string{
		"encrypt_query_param": encrypted,
		"aes_key":             aesKeyValue,
		"downloaded":          "false",
	}
	var att *Attachment
	if encrypted != "" {
		url := buildCDNDownloadURL(cfg.CDNBaseURL.String(), encrypted)
		data["url"] = url
		att = &Attachment{URL: url, Name: name}
	}
	return Segment{Type: segType, Data: data, Attach: att}
}
