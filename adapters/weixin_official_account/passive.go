package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"strconv"
	"strings"
)

// PassiveReply describes a passive XML reply sent synchronously to a WeChat
// official account callback (within the 5 second window).
type PassiveReply struct {
	ToUser     string
	FromUser   string
	CreateTime int64
	MsgType    string // text | image | news
	Content    string
	MediaID    string
	Articles   []NewsArticle
}

type NewsArticle struct {
	Title       string
	Description string
	PicURL      string
	URL         string
}

func escapeCDATA(s string) string {
	return strings.ReplaceAll(s, "]]>", "]]]]><![CDATA[>")
}

func cdata(s string) string {
	return "<![CDATA[" + escapeCDATA(s) + "]]>"
}

// buildOfficialPassiveReplyXML renders the official-account reply XML for text,
// image and news messages.
func buildOfficialPassiveReplyXML(reply PassiveReply) ([]byte, error) {
	msgType := strings.ToLower(strings.TrimSpace(reply.MsgType))
	if msgType == "" {
		msgType = "text"
	}
	toUser := reply.ToUser
	fromUser := reply.FromUser
	if toUser == "" || fromUser == "" {
		return nil, fmt.Errorf("weixin_official_account: passive reply requires ToUser and FromUser")
	}
	createTime := reply.CreateTime
	var body strings.Builder
	body.WriteString("<xml>")
	body.WriteString("<ToUserName>" + cdata(toUser) + "</ToUserName>")
	body.WriteString("<FromUserName>" + cdata(fromUser) + "</FromUserName>")
	body.WriteString("<CreateTime>" + strconv.FormatInt(createTime, 10) + "</CreateTime>")
	body.WriteString("<MsgType>" + cdata(msgType) + "</MsgType>")
	switch msgType {
	case "text":
		body.WriteString("<Content>" + cdata(reply.Content) + "</Content>")
	case "image":
		if strings.TrimSpace(reply.MediaID) == "" {
			return nil, fmt.Errorf("weixin_official_account: image passive reply requires media_id")
		}
		body.WriteString("<Image><MediaId>" + cdata(reply.MediaID) + "</MediaId></Image>")
	case "news":
		if len(reply.Articles) == 0 {
			return nil, fmt.Errorf("weixin_official_account: news passive reply requires at least one article")
		}
		if len(reply.Articles) > 8 {
			return nil, fmt.Errorf("weixin_official_account: news passive reply supports at most 8 articles")
		}
		body.WriteString("<ArticleCount>" + strconv.Itoa(len(reply.Articles)) + "</ArticleCount>")
		body.WriteString("<Articles>")
		for _, a := range reply.Articles {
			body.WriteString("<item>")
			body.WriteString("<Title>" + cdata(a.Title) + "</Title>")
			body.WriteString("<Description>" + cdata(a.Description) + "</Description>")
			body.WriteString("<PicUrl>" + cdata(a.PicURL) + "</PicUrl>")
			body.WriteString("<Url>" + cdata(a.URL) + "</Url>")
			body.WriteString("</item>")
		}
		body.WriteString("</Articles>")
	default:
		return nil, fmt.Errorf("weixin_official_account: unsupported passive reply type %q", reply.MsgType)
	}
	body.WriteString("</xml>")
	return []byte(body.String()), nil
}

// encryptOfficialPassiveReply wraps a plaintext reply XML in the encrypted
// WXBizMsgCrypt response envelope.
func encryptOfficialPassiveReply(plain []byte, token, appID, timestamp, nonce string, key []byte) (string, error) {
	enc, sig, err := encryptOfficialEnvelope(plain, token, timestamp, nonce, appID, key)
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

type officialPassiveEnvelopeXML struct {
	XMLName      xml.Name `xml:"xml"`
	Encrypt      string   `xml:"Encrypt"`
	MsgSignature string   `xml:"MsgSignature"`
	TimeStamp    string   `xml:"TimeStamp"`
	Nonce        string   `xml:"Nonce"`
}

func randomNonce(nBytes int) string {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", 1700000000000000000)
	}
	return hex.EncodeToString(b)
}
