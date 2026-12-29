package main

import (
	"strconv"
	"strings"
	"time"

	"github.com/wzaidev/gooq/event"
	"github.com/wzaidev/gooq/message"
)

// EventPayload is the JSON object carried in adapter.emit's event field. It
// mirrors the fields parsed by wzai's externalAdapter.dispatchEvent (plus
// text/message segments for hosts that decode structured messages).
type EventPayload struct {
	Kind        string     `json:"kind,omitempty"`
	Type        string     `json:"type,omitempty"`
	Adapter     string     `json:"adapter,omitempty"`
	BotID       string     `json:"bot_id,omitempty"`
	Time        int64      `json:"time,omitempty"`
	MessageType string     `json:"message_type,omitempty"`
	SubType     string     `json:"sub_type,omitempty"`
	UserID      string     `json:"user_id,omitempty"`
	GroupID     string     `json:"group_id,omitempty"`
	GroupName   string     `json:"group_name,omitempty"`
	MessageID   string     `json:"message_id,omitempty"`
	RawMessage  string     `json:"raw_message,omitempty"`
	Text        string     `json:"text,omitempty"`
	QuoteID     string     `json:"quote_id,omitempty"`
	Sender      SenderInfo `json:"sender"`
	Message     *Message   `json:"message,omitempty"`
	IsToMe      bool       `json:"is_to_me,omitempty"`
	At          []string   `json:"at,omitempty"`

	NoticeType  string `json:"notice_type,omitempty"`
	RequestType string `json:"request_type,omitempty"`
	OperatorID  string `json:"operator_id,omitempty"`
	Flag        string `json:"flag,omitempty"`
	Comment     string `json:"comment,omitempty"`
}

func normalizeUnixSeconds(ts int64) int64 {
	if ts <= 0 {
		return ts
	}
	for i := 0; i < 3 && ts > 100_000_000_000; i++ {
		ts /= 1000
	}
	return ts
}

func eventTime(unixSeconds, now int64) int64 {
	if ts := normalizeUnixSeconds(unixSeconds); ts > 0 {
		return ts
	}
	if ts := normalizeUnixSeconds(now); ts > 0 {
		return ts
	}
	return time.Now().Unix()
}

func roleFromGooq(role message.GroupMemberRole) string {
	switch role {
	case message.GroupMemberRoleOwner:
		return "owner"
	case message.GroupMemberRoleAdmin:
		return "admin"
	case message.GroupMemberRoleMember:
		return "member"
	default:
		return "member"
	}
}

func uinString(uin int64) string {
	if uin <= 0 {
		return ""
	}
	return strconv.FormatInt(uin, 10)
}

// convertMessageEvent converts a gooq MessageReceiveEvent into an
// EventPayload. Group messages always carry sender role owner/admin/member so
// host permission checks work without decoding Raw.
func convertMessageEvent(e event.MessageReceiveEvent, botID string, now int64) *EventPayload {
	msg := e.Message
	if msg == nil {
		return nil
	}
	messageType := "private"
	groupID := ""
	switch msg.Scene {
	case message.MessageSceneGroup:
		messageType = "group"
		groupID = uinString(msg.PeerUIN)
	case message.MessageSceneFriend:
		messageType = "private"
	case message.MessageSceneTemp:
		messageType = "private"
		groupID = uinString(msg.PeerUIN)
	}

	senderUIN := msg.SenderUIN
	if senderUIN <= 0 && messageType == "private" {
		senderUIN = msg.PeerUIN
	}
	userID := uinString(senderUIN)
	nickname := ""
	card := ""
	role := ""
	if msg.ExtraInfo != nil {
		nickname = msg.ExtraInfo.Nick
		card = msg.ExtraInfo.GroupCard
		if messageType == "group" {
			role = roleFromGooq(msg.ExtraInfo.Role)
		}
	} else if messageType == "group" {
		role = "member"
	}

	converted := convertIncomingMessage(msg)
	messageID := ""
	if msg.Sequence > 0 {
		messageID = strconv.FormatInt(msg.Sequence, 10)
	} else if msg.ClientSequence > 0 {
		messageID = strconv.FormatInt(msg.ClientSequence, 10)
	}
	isToMe := false
	if botID != "" {
		for _, target := range converted.AtOf() {
			if target == botID {
				isToMe = true
				break
			}
		}
	}
	return &EventPayload{
		Kind:        "message",
		Type:        "message." + messageType,
		Adapter:     adapterName,
		BotID:       botID,
		Time:        eventTime(msg.Timestamp, now),
		MessageType: messageType,
		UserID:      userID,
		GroupID:     groupID,
		MessageID:   messageID,
		RawMessage:  converted.Raw,
		Text:        converted.Text(),
		QuoteID:     converted.QuoteID(),
		Sender: SenderInfo{
			UserID:   userID,
			Nickname: nickname,
			Card:     card,
			Role:     role,
		},
		Message: converted,
		IsToMe:  isToMe,
		At:      converted.AtOf(),
	}
}

func baseNotice(noticeType, subType string) *EventPayload {
	return &EventPayload{
		Kind:       "notice",
		Type:       "notice." + noticeType,
		Adapter:    adapterName,
		Time:       time.Now().Unix(),
		NoticeType: noticeType,
		SubType:    subType,
		Sender:     SenderInfo{},
	}
}

func convertRecallEvent(e event.MessageRecallEvent) *EventPayload {
	if e.Scene == message.MessageSceneGroup {
		ev := baseNotice("group.recall", "")
		ev.GroupID = uinString(e.PeerUIN)
		ev.UserID = firstNonEmpty(uinString(e.SenderUIN), uinString(e.OperatorUIN))
		ev.OperatorID = uinString(e.OperatorUIN)
		ev.MessageID = strconv.FormatInt(e.MessageSeq, 10)
		return ev
	}
	ev := baseNotice("friend.recall", "")
	ev.UserID = firstNonEmpty(uinString(e.SenderUIN), uinString(e.PeerUIN))
	ev.OperatorID = uinString(e.OperatorUIN)
	ev.MessageID = strconv.FormatInt(e.MessageSeq, 10)
	return ev
}

func convertGroupNudgeEvent(e event.GroupNudgeEvent) *EventPayload {
	ev := baseNotice("group.poke", "")
	ev.GroupID = uinString(e.GroupUIN)
	ev.UserID = uinString(e.SenderUIN)
	ev.OperatorID = uinString(e.SenderUIN)
	if target := uinString(e.ReceiverUIN); target != "" {
		ev.At = []string{target}
	}
	ev.Comment = e.DisplayAction
	return ev
}

func convertFriendNudgeEvent(e event.FriendNudgeEvent) *EventPayload {
	if e.IsSelfSend && !e.IsSelfReceive {
		return nil
	}
	ev := baseNotice("friend.poke", "")
	ev.UserID = uinString(e.UserUIN)
	ev.OperatorID = uinString(e.UserUIN)
	ev.IsToMe = e.IsSelfReceive
	ev.Comment = e.DisplayAction
	return ev
}

func convertGroupMemberIncreaseEvent(e event.GroupMemberIncreaseEvent) *EventPayload {
	ev := baseNotice("group.increase", "")
	ev.GroupID = uinString(e.GroupUIN)
	ev.UserID = uinString(e.UserUIN)
	if e.OperatorUIN != nil {
		ev.OperatorID = uinString(*e.OperatorUIN)
	} else if e.InvitorUIN != nil {
		ev.OperatorID = uinString(*e.InvitorUIN)
	}
	return ev
}

func convertGroupMemberDecreaseEvent(e event.GroupMemberDecreaseEvent) *EventPayload {
	ev := baseNotice("group.decrease", "")
	ev.GroupID = uinString(e.GroupUIN)
	ev.UserID = uinString(e.UserUIN)
	if e.OperatorUIN != nil {
		ev.OperatorID = uinString(*e.OperatorUIN)
	}
	return ev
}

func convertGroupAdminChangeEvent(e event.GroupAdminChangeEvent) *EventPayload {
	sub := "unset"
	if e.IsSet {
		sub = "set"
	}
	ev := baseNotice("group.admin", sub)
	ev.GroupID = uinString(e.GroupUIN)
	ev.UserID = uinString(e.UserUIN)
	ev.OperatorID = uinString(e.OperatorUIN)
	return ev
}

func convertGroupDisbandEvent(e event.GroupDisbandEvent) *EventPayload {
	ev := baseNotice("group.disband", "")
	ev.GroupID = uinString(e.GroupUIN)
	ev.OperatorID = uinString(e.OperatorUIN)
	return ev
}

func convertGroupNameChangeEvent(e event.GroupNameChangeEvent) *EventPayload {
	ev := baseNotice("group.name", "")
	ev.GroupID = uinString(e.GroupUIN)
	ev.OperatorID = uinString(e.OperatorUIN)
	ev.Comment = e.NewGroupName
	return ev
}

func convertGroupReactionEvent(e event.GroupMessageReactionEvent) *EventPayload {
	ev := baseNotice("group.reaction", "")
	ev.GroupID = uinString(e.GroupUIN)
	ev.UserID = uinString(e.UserUIN)
	ev.MessageID = strconv.FormatInt(e.MessageSeq, 10)
	ev.Comment = e.FaceID
	return ev
}

func convertFriendRequestEvent(e event.FriendRequestEvent) *EventPayload {
	return &EventPayload{
		Kind:        "request",
		Type:        "request.friend",
		Adapter:     adapterName,
		Time:        time.Now().Unix(),
		RequestType: "friend",
		UserID:      uinString(e.InitiatorUIN),
		Comment:     e.Comment,
		Sender:      SenderInfo{UserID: uinString(e.InitiatorUIN)},
	}
}

func convertGroupJoinRequestEvent(e event.GroupJoinRequestEvent) *EventPayload {
	return &EventPayload{
		Kind:        "request",
		Type:        "request.group.add",
		Adapter:     adapterName,
		Time:        time.Now().Unix(),
		RequestType: "group",
		SubType:     "add",
		UserID:      uinString(e.InitiatorUIN),
		GroupID:     uinString(e.GroupUIN),
		Comment:     e.Comment,
		Flag:        strconv.FormatInt(e.NotificationSeq, 10),
		Sender:      SenderInfo{UserID: uinString(e.InitiatorUIN)},
	}
}

func isSelfMessage(ev *EventPayload, botID string) bool {
	if ev == nil || botID == "" {
		return false
	}
	return strings.TrimSpace(ev.UserID) == botID || strings.TrimSpace(ev.Sender.UserID) == botID
}

func convertGroupMuteEvent(e event.GroupMuteEvent) *EventPayload {
	sub := "unmute"
	if e.Duration > 0 {
		sub = "mute"
	}
	ev := baseNotice("group.mute", sub)
	ev.GroupID = uinString(e.GroupUIN)
	ev.UserID = uinString(e.UserUIN)
	ev.OperatorID = uinString(e.OperatorUIN)
	ev.Comment = strconv.FormatInt(int64(e.Duration), 10)
	return ev
}

func convertGroupWholeMuteEvent(e event.GroupWholeMuteEvent) *EventPayload {
	sub := "off"
	if e.IsMute {
		sub = "on"
	}
	ev := baseNotice("group.whole_mute", sub)
	ev.GroupID = uinString(e.GroupUIN)
	ev.OperatorID = uinString(e.OperatorUIN)
	return ev
}

func convertGroupInvitedJoinRequestEvent(e event.GroupInvitedJoinRequestEvent) *EventPayload {
	return &EventPayload{
		Kind:        "request",
		Type:        "request.group.invite",
		Adapter:     adapterName,
		Time:        time.Now().Unix(),
		RequestType: "group",
		SubType:     "invite",
		UserID:      uinString(e.InitiatorUIN),
		GroupID:     uinString(e.GroupUIN),
		OperatorID:  uinString(e.TargetUserUIN),
		Flag:        strconv.FormatInt(e.NotificationSeq, 10),
		Sender:      SenderInfo{UserID: uinString(e.InitiatorUIN)},
	}
}

func convertGroupInvitationEvent(e event.GroupInvitationEvent) *EventPayload {
	return &EventPayload{
		Kind:        "request",
		Type:        "request.group.invitation",
		Adapter:     adapterName,
		Time:        time.Now().Unix(),
		RequestType: "group",
		SubType:     "invitation",
		UserID:      uinString(e.InitiatorUIN),
		GroupID:     uinString(e.GroupUIN),
		Flag:        strconv.FormatInt(e.InvitationSeq, 10),
		Sender:      SenderInfo{UserID: uinString(e.InitiatorUIN)},
	}
}

func convertFriendFileUploadEvent(e event.FriendFileUploadEvent) *EventPayload {
	if e.IsSelf {
		return nil
	}
	ev := baseNotice("friend.file_upload", "")
	ev.UserID = uinString(e.UserUIN)
	ev.MessageID = e.FileID
	ev.Comment = e.FileName
	ev.Sender = SenderInfo{UserID: uinString(e.UserUIN)}
	return ev
}

func convertFriendDeletedEvent(e event.FriendDeletedEvent) *EventPayload {
	ev := baseNotice("friend.deleted", "")
	ev.UserID = uinString(e.UserUIN)
	ev.OperatorID = uinString(e.UserUIN)
	ev.Sender = SenderInfo{UserID: uinString(e.UserUIN)}
	return ev
}

func convertPinChangedEvent(e event.PinChangedEvent) *EventPayload {
	notice := "friend.pin"
	ev := baseNotice(notice, "unpinned")
	if e.IsPinned {
		ev.SubType = "pinned"
	}
	if e.Scene == message.MessageSceneGroup {
		ev.Type = "notice.group.pin"
		ev.NoticeType = "group.pin"
		ev.GroupID = uinString(e.PeerUIN)
	} else {
		ev.UserID = uinString(e.PeerUIN)
	}
	return ev
}

func convertFriendDNDEvent(e event.FriendDoNotDisturbChangeEvent) *EventPayload {
	sub := "off"
	if e.IsDoNotDisturb {
		sub = "on"
	}
	ev := baseNotice("friend.dnd", sub)
	ev.UserID = uinString(e.UserUIN)
	ev.OperatorID = uinString(e.UserUIN)
	return ev
}
