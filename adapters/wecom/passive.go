package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

type passiveReply struct {
	ToUser      string
	FromUser    string
	CreateTime  int64
	MsgType     string
	Content     string
	MediaID     string
	Title       string
	Description string
	URL         string
	PicURL      string
}

func escapeCDATASafe(s string) string {
	return strings.ReplaceAll(s, "]]>", "]]]]><![CDATA[>")
}

func cdata(s string) string {
	return "<![CDATA[" + escapeCDATASafe(s) + "]]>"
}

// buildWecomPassiveReplyXML renders a passive reply XML for text/image/voice/
// video/file/link messages.
func buildWecomPassiveReplyXML(reply passiveReply) ([]byte, error) {
	msgType := strings.ToLower(strings.TrimSpace(reply.MsgType))
	if msgType == "" {
		msgType = "text"
	}
	if reply.ToUser == "" || reply.FromUser == "" {
		return nil, fmt.Errorf("wecom: passive reply requires ToUser and FromUser")
	}
	var b strings.Builder
	b.WriteString("<xml>")
	b.WriteString("<ToUserName>" + cdata(reply.ToUser) + "</ToUserName>")
	b.WriteString("<FromUserName>" + cdata(reply.FromUser) + "</FromUserName>")
	b.WriteString("<CreateTime>" + strconv.FormatInt(reply.CreateTime, 10) + "</CreateTime>")
	b.WriteString("<MsgType>" + cdata(msgType) + "</MsgType>")
	switch msgType {
	case "text":
		b.WriteString("<Content>" + cdata(reply.Content) + "</Content>")
	case "image":
		if strings.TrimSpace(reply.MediaID) == "" {
			return nil, fmt.Errorf("wecom: image passive reply requires media_id")
		}
		b.WriteString("<Image><MediaId>" + cdata(reply.MediaID) + "</MediaId></Image>")
	case "voice":
		if strings.TrimSpace(reply.MediaID) == "" {
			return nil, fmt.Errorf("wecom: voice passive reply requires media_id")
		}
		b.WriteString("<Voice><MediaId>" + cdata(reply.MediaID) + "</MediaId></Voice>")
	case "video":
		if strings.TrimSpace(reply.MediaID) == "" {
			return nil, fmt.Errorf("wecom: video passive reply requires media_id")
		}
		b.WriteString("<Video><MediaId>" + cdata(reply.MediaID) + "</MediaId>")
		if reply.Title != "" {
			b.WriteString("<Title>" + cdata(reply.Title) + "</Title>")
		}
		if reply.Description != "" {
			b.WriteString("<Description>" + cdata(reply.Description) + "</Description>")
		}
		b.WriteString("</Video>")
	case "file":
		if strings.TrimSpace(reply.MediaID) == "" {
			return nil, fmt.Errorf("wecom: file passive reply requires media_id")
		}
		b.WriteString("<File><MediaId>" + cdata(reply.MediaID) + "</MediaId></File>")
	case "link":
		b.WriteString("<Link><Title>" + cdata(reply.Title) + "</Title><Description>" + cdata(reply.Description) + "</Description><Url>" + cdata(reply.URL) + "</Url><PicUrl>" + cdata(reply.PicURL) + "</PicUrl></Link>")
	default:
		return nil, fmt.Errorf("wecom: unsupported passive reply type %q", reply.MsgType)
	}
	b.WriteString("</xml>")
	return []byte(b.String()), nil
}

// encryptWecomPassiveReply wraps the plaintext reply in an encrypted envelope.
func encryptWecomPassiveReply(plain []byte, token, corpID, timestamp, nonce string, key []byte) (string, error) {
	enc, sig, err := encryptWecomEnvelope(plain, token, timestamp, nonce, corpID, key)
	if err != nil {
		return "", err
	}
	return "<xml>" +
		"<Encrypt>" + cdata(enc) + "</Encrypt>" +
		"<MsgSignature>" + cdata(sig) + "</MsgSignature>" +
		"<TimeStamp>" + timestamp + "</TimeStamp>" +
		"<Nonce>" + cdata(nonce) + "</Nonce>" +
		"</xml>", nil
}

type wecomPassiveEnvelopeXML struct {
	Encrypt      string `xml:"Encrypt"`
	MsgSignature string `xml:"MsgSignature"`
	TimeStamp    string `xml:"TimeStamp"`
	Nonce        string `xml:"Nonce"`
}

func randomNonce(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", 1700000000000000000)
	}
	return hex.EncodeToString(b)
}
