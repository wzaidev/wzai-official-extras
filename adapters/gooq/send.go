package main

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/wzaidev/gooq/client"
	"github.com/wzaidev/gooq/message"
)

func sendMessage(ctx context.Context, cli pcClient, target MessageTarget, m *Message) (*SentMessage, error) {
	if cli == nil {
		return nil, errors.New("gooq: bot is not connected")
	}
	if m == nil {
		return nil, errors.New("gooq: nil message")
	}
	segments, err := toOutgoingSegments(m)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sendCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	targetType := strings.ToLower(strings.TrimSpace(target.Type))
	if targetType == "" {
		if strings.TrimSpace(target.GroupID) != "" {
			targetType = "group"
		} else {
			targetType = "private"
		}
	}
	var result message.BotOutgoingMessageResult
	switch targetType {
	case "group":
		groupID, err := parsePositiveID(target.GroupID)
		if err != nil {
			return nil, fmt.Errorf("gooq: bad group_id %q: %w", target.GroupID, err)
		}
		result, err = cli.SendGroupMessage(sendCtx, groupID, segments, client.MessageSendOptions{})
		if err != nil {
			return nil, fmt.Errorf("gooq: group send failed: %w", err)
		}
	case "private":
		userID, err := parsePositiveID(target.UserID)
		if err != nil {
			return nil, fmt.Errorf("gooq: bad user_id %q: %w", target.UserID, err)
		}
		result, err = cli.SendFriendMessage(sendCtx, userID, segments, client.MessageSendOptions{})
		if err != nil {
			return nil, fmt.Errorf("gooq: private send failed: %w", err)
		}
	default:
		return nil, fmt.Errorf("gooq: unsupported target type %q", target.Type)
	}
	id := result.Sequence
	if id == 0 && result.ClientSequence != nil {
		id = *result.ClientSequence
	}
	return &SentMessage{MessageID: strconv.FormatInt(id, 10)}, nil
}

func parsePositiveID(raw string) (int64, error) {
	id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return 0, err
	}
	if id <= 0 {
		return 0, errors.New("must be positive")
	}
	return id, nil
}

func recallMessage(ctx context.Context, cli pcClient, messageID, groupID, userID string) error {
	if cli == nil {
		return errors.New("gooq: bot is not connected")
	}
	seq, err := parseMessageSequence(messageID)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	recallCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if strings.TrimSpace(groupID) != "" {
		gid, err := parsePositiveID(groupID)
		if err != nil {
			return fmt.Errorf("gooq: bad group_id %q: %w", groupID, err)
		}
		if err := cli.RecallGroupMessage(recallCtx, gid, seq); err != nil {
			return fmt.Errorf("gooq: group recall failed: %w", err)
		}
		return nil
	}
	if strings.TrimSpace(userID) != "" {
		uid, err := parsePositiveID(userID)
		if err != nil {
			return fmt.Errorf("gooq: bad user_id %q: %w", userID, err)
		}
		if err := cli.RecallFriendMessage(recallCtx, uid, seq); err != nil {
			return fmt.Errorf("gooq: private recall failed: %w", err)
		}
		return nil
	}
	return errors.New("gooq: recall requires group_id or user_id alongside message_id")
}

func parseMessageSequence(raw string) (int64, error) {
	raw = strings.TrimSpace(raw)
	if i := strings.IndexByte(raw, ':'); i > 0 {
		raw = raw[:i]
	}
	seq, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || seq <= 0 {
		return 0, fmt.Errorf("gooq: invalid message id %q", raw)
	}
	return seq, nil
}
