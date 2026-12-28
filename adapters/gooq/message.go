package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/wzaidev/gooq/message"
)

// convertIncomingMessage builds the wire Message view of a gooq incoming
// message. Media segments expose gooq's file/ID metadata; gooq's incoming
// model does not provide direct HTTP URLs for images.
func convertIncomingMessage(msg *message.BotIncomingMessage) *Message {
	out := &Message{}
	if msg == nil {
		return out
	}
	for _, seg := range msg.Segments {
		converted, ok := convertIncomingSegment(seg)
		if ok && converted.Type != "" {
			out.Segments = append(out.Segments, converted)
		}
	}
	out.Raw = incomingRawText(msg.Segments)
	return out
}

func convertIncomingSegment(seg message.IncomingSegment) (Segment, bool) {
	switch s := seg.(type) {
	case *message.IncomingText:
		return Segment{Type: "text", Data: map[string]string{"text": s.Text}}, true
	case message.IncomingText:
		return Segment{Type: "text", Data: map[string]string{"text": s.Text}}, true
	case *message.IncomingMention:
		return mentionSegment(s), true
	case message.IncomingMention:
		return mentionSegment(&s), true
	case *message.IncomingFace:
		return Segment{Type: "face", Data: map[string]string{
			"id":      strconv.FormatInt(int64(s.FaceID), 10),
			"summary": s.Summary,
		}}, true
	case message.IncomingFace:
		return convertIncomingSegment(&s)
	case *message.IncomingReply:
		id := strconv.FormatInt(s.Sequence, 10)
		data := map[string]string{
			"id":        id,
			"seq":       id,
			"user_id":   strconv.FormatInt(s.SenderUIN, 10),
			"timestamp": strconv.FormatInt(s.Timestamp, 10),
		}
		if s.SenderName != nil {
			data["name"] = *s.SenderName
		}
		return Segment{Type: "reply", Data: data}, true
	case message.IncomingReply:
		return convertIncomingSegment(&s)
	case *message.IncomingImage:
		return imageIncomingSegment(s), true
	case message.IncomingImage:
		return convertIncomingSegment(&s)
	case *message.IncomingRecord:
		return Segment{
			Type: "record",
			Data: map[string]string{
				"id":       s.FileID,
				"file":     s.FileID,
				"hash":     s.FileHash,
				"duration": strconv.FormatInt(int64(s.Duration), 10),
				"size":     strconv.FormatInt(s.FileSize, 10),
				"format":   strconv.FormatInt(int64(s.VoiceFormat), 10),
			},
			Attach: &Attachment{ID: s.FileID, Size: s.FileSize},
		}, true
	case message.IncomingRecord:
		return convertIncomingSegment(&s)
	case *message.IncomingVideo:
		return Segment{
			Type: "video",
			Data: map[string]string{
				"id":       s.FileID,
				"file":     s.FileID,
				"width":    strconv.FormatInt(int64(s.Width), 10),
				"height":   strconv.FormatInt(int64(s.Height), 10),
				"duration": strconv.FormatInt(int64(s.Duration), 10),
			},
			Attach: &Attachment{ID: s.FileID},
		}, true
	case message.IncomingVideo:
		return convertIncomingSegment(&s)
	case *message.IncomingFile:
		data := map[string]string{
			"id":   s.FileID,
			"file": s.FileID,
			"name": s.FileName,
			"size": strconv.FormatInt(s.FileSize, 10),
		}
		if s.FileHash != nil {
			data["hash"] = *s.FileHash
		}
		return Segment{Type: "file", Data: data, Attach: &Attachment{ID: s.FileID, Name: s.FileName, Size: s.FileSize}}, true
	case message.IncomingFile:
		return convertIncomingSegment(&s)
	case *message.IncomingForward:
		preview := strings.Join(s.Preview, "\n")
		return Segment{Type: "forward", Data: map[string]string{
			"id":      s.ResID,
			"title":   s.Title,
			"summary": s.Summary,
			"preview": preview,
		}}, true
	case message.IncomingForward:
		return convertIncomingSegment(&s)
	case *message.IncomingMarketFace:
		return Segment{
			Type: "image",
			Data: map[string]string{
				"url":     s.URL,
				"summary": s.Summary,
				"id":      s.EmojiID,
			},
			Attach: &Attachment{URL: s.URL, Name: s.Summary},
		}, true
	case message.IncomingMarketFace:
		return convertIncomingSegment(&s)
	case *message.IncomingLightApp:
		return Segment{Type: "json", Data: map[string]string{
			"data":     s.JSONPayload,
			"app_name": s.AppName,
		}}, true
	case message.IncomingLightApp:
		return convertIncomingSegment(&s)
	case *message.IncomingMarkdown:
		return Segment{Type: "markdown", Data: map[string]string{"content": s.Content}}, true
	case message.IncomingMarkdown:
		return convertIncomingSegment(&s)
	default:
		return Segment{}, false
	}
}

func mentionSegment(s *message.IncomingMention) Segment {
	qq := "all"
	if s.UIN != nil {
		qq = strconv.FormatInt(*s.UIN, 10)
	}
	data := map[string]string{"qq": qq, "display": s.Name}
	if s.UID != nil {
		data["uid"] = *s.UID
	}
	return Segment{Type: "at", Data: data}
}

func imageIncomingSegment(s *message.IncomingImage) Segment {
	data := map[string]string{
		"id":       s.FileID,
		"file":     s.FileID,
		"width":    strconv.FormatInt(int64(s.Width), 10),
		"height":   strconv.FormatInt(int64(s.Height), 10),
		"summary":  s.Summary,
		"sub_type": strconv.FormatInt(int64(s.SubType), 10),
	}
	return Segment{
		Type:   "image",
		Data:   data,
		Attach: &Attachment{ID: s.FileID, Name: s.FileID},
	}
}

func incomingRawText(segments []message.IncomingSegment) string {
	var b strings.Builder
	for _, seg := range segments {
		if seg == nil {
			continue
		}
		b.WriteString(seg.String())
	}
	return b.String()
}

// imageResolver turns one image segment into a gooq media source and format.
// It is injectable so conversion can be tested without filesystem/network.
type imageResolver func(seg Segment) (message.MediaSource, message.ImageFormat, int32, int32, error)

func toOutgoingSegments(m *Message) ([]message.OutgoingSegment, error) {
	return toOutgoingSegmentsWith(m, resolveImageSegment)
}

func toOutgoingSegmentsWith(m *Message, images imageResolver) ([]message.OutgoingSegment, error) {
	if m == nil {
		return nil, errors.New("gooq: nil message")
	}
	out := make([]message.OutgoingSegment, 0, len(m.Segments))
	for index, seg := range m.Segments {
		switch seg.Type {
		case "text":
			text := seg.Text()
			if text == "" {
				continue
			}
			out = append(out, message.OutgoingText{Text: text})
		case "at":
			qq := strings.TrimSpace(seg.Data["qq"])
			if qq == "" {
				qq = strings.TrimSpace(seg.Data["user_id"])
			}
			name := strings.TrimSpace(seg.Data["display"])
			if name == "" {
				name = strings.TrimSpace(seg.Data["name"])
			}
			if qq == "all" || qq == "" {
				if name == "" {
					name = "全体成员"
				}
				out = append(out, message.OutgoingMention{UIN: nil, Name: name})
				continue
			}
			uin, err := strconv.ParseInt(qq, 10, 64)
			if err != nil || uin <= 0 {
				return nil, fmt.Errorf("gooq: segment %d: invalid at target %q", index, qq)
			}
			if name == "" {
				name = qq
			}
			uinCopy := uin
			out = append(out, message.OutgoingMention{UIN: &uinCopy, Name: name})
		case "reply":
			seq, err := replySequence(seg)
			if err != nil {
				return nil, fmt.Errorf("gooq: segment %d: %w", index, err)
			}
			out = append(out, message.OutgoingReply{Sequence: seq})
		case "face":
			id, err := strconv.ParseInt(strings.TrimSpace(firstNonEmpty(seg.Data["id"], seg.Data["face_id"])), 10, 32)
			if err != nil {
				return nil, fmt.Errorf("gooq: segment %d: invalid face id", index)
			}
			out = append(out, message.OutgoingFace{FaceID: int32(id)})
		case "image":
			if images == nil {
				return nil, fmt.Errorf("gooq: segment %d: image resolver is required", index)
			}
			raw, format, width, height, err := images(seg)
			if err != nil {
				return nil, fmt.Errorf("gooq: segment %d: image: %w", index, err)
			}
			summary := strings.TrimSpace(seg.Data["summary"])
			if summary == "" && seg.Attach != nil {
				summary = strings.TrimSpace(seg.Attach.Name)
			}
			if summary == "" {
				summary = "[图片]"
			}
			out = append(out, message.OutgoingImage{
				Raw: raw, Format: format, Width: width, Height: height,
				SubType: message.ImageSubTypeNormal, Summary: summary,
			})
		default:
			return nil, fmt.Errorf("gooq: segment %d: type %q is not supported", index, seg.Type)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("gooq: message has no sendable segments")
	}
	return out, nil
}

func replySequence(seg Segment) (int64, error) {
	if raw := strings.TrimSpace(firstNonEmpty(seg.Data["seq"], seg.Data["id"], seg.Data["message_id"])); raw != "" {
		if i := strings.IndexByte(raw, ':'); i > 0 {
			raw = raw[:i]
		}
		seq, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || seq < 0 {
			return 0, fmt.Errorf("invalid reply message id %q", raw)
		}
		return seq, nil
	}
	return 0, errors.New("reply segment requires id or seq")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func resolveImageSegment(seg Segment) (message.MediaSource, message.ImageFormat, int32, int32, error) {
	att := seg.Attach
	var data []byte
	var name, mime string
	if att != nil {
		data = append([]byte(nil), att.Data...)
		name = att.Name
		mime = att.Mime
	}
	width := parseInt32(seg.Data["width"])
	height := parseInt32(seg.Data["height"])
	if len(data) == 0 {
		ref := ""
		if att != nil {
			ref = strings.TrimSpace(att.URL)
			if ref == "" {
				ref = strings.TrimSpace(att.File)
			}
			if mime == "" {
				mime = att.Mime
			}
			if name == "" {
				name = att.Name
			}
		}
		if ref == "" {
			ref = strings.TrimSpace(firstNonEmpty(seg.Data["url"], seg.Data["file"]))
		}
		if ref == "" {
			return nil, 0, 0, 0, errors.New("missing image data, url, or file")
		}
		fetched, fetchedName, fetchedMime, err := loadImageRef(ref, name, mime)
		if err != nil {
			return nil, 0, 0, 0, err
		}
		data, name, mime = fetched, fetchedName, fetchedMime
	}
	format, ok := detectImageFormat(mime, name, data)
	if !ok {
		return nil, 0, 0, 0, errors.New("cannot determine image format (png/jpeg/gif/bmp/webp/tiff)")
	}
	return message.NewBytesMediaSource(data), format, width, height, nil
}

func loadImageRef(ref, name, mime string) ([]byte, string, string, error) {
	lower := strings.ToLower(ref)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		client := &http.Client{Timeout: 20 * time.Second}
		resp, err := client.Get(ref)
		if err != nil {
			return nil, "", "", fmt.Errorf("fetch image: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, "", "", fmt.Errorf("fetch image: unexpected status %s", resp.Status)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		if err != nil {
			return nil, "", "", fmt.Errorf("read image: %w", err)
		}
		if name == "" {
			name = ref
		}
		if mime == "" {
			mime = resp.Header.Get("Content-Type")
		}
		return data, name, mime, nil
	}
	data, err := os.ReadFile(ref)
	if err != nil {
		return nil, "", "", fmt.Errorf("read image file: %w", err)
	}
	if name == "" {
		name = ref
	}
	return data, name, mime, nil
}

func detectImageFormat(mime, name string, data []byte) (message.ImageFormat, bool) {
	mime = strings.ToLower(strings.TrimSpace(mime))
	if i := strings.IndexByte(mime, ';'); i >= 0 {
		mime = strings.TrimSpace(mime[:i])
	}
	switch mime {
	case "image/png":
		return message.ImageFormatPNG, true
	case "image/jpeg", "image/jpg":
		return message.ImageFormatJPEG, true
	case "image/gif":
		return message.ImageFormatGIF, true
	case "image/bmp":
		return message.ImageFormatBMP, true
	case "image/webp":
		return message.ImageFormatWEBP, true
	case "image/tiff":
		return message.ImageFormatTIFF, true
	}
	if len(data) >= 8 {
		switch {
		case data[0] == 0x89 && data[1] == 'P' && data[2] == 'N' && data[3] == 'G':
			return message.ImageFormatPNG, true
		case data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF:
			return message.ImageFormatJPEG, true
		case string(data[:3]) == "GIF":
			return message.ImageFormatGIF, true
		case data[0] == 'B' && data[1] == 'M':
			return message.ImageFormatBMP, true
		case string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
			return message.ImageFormatWEBP, true
		case (data[0] == 'I' && data[1] == 'I') || (data[0] == 'M' && data[1] == 'M'):
			return message.ImageFormatTIFF, true
		}
	}
	if name != "" {
		ext := name
		if i := strings.LastIndexByte(ext, '?'); i >= 0 {
			ext = ext[:i]
		}
		if i := strings.LastIndexByte(ext, '.'); i >= 0 {
			ext = ext[i+1:]
		}
		if format, ok := message.ImageFormatFromExtension(ext); ok {
			return format, true
		}
	}
	if strings.Contains(mime, "png") {
		return message.ImageFormatPNG, true
	}
	if strings.Contains(mime, "jpeg") || strings.Contains(mime, "jpg") {
		return message.ImageFormatJPEG, true
	}
	return 0, false
}

func parseInt32(s string) int32 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 32)
	if err != nil || n < 0 {
		return 0
	}
	return int32(n)
}
