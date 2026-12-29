package main

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wzaidev/gooq/client"
	"github.com/wzaidev/gooq/event"
	gooqmessage "github.com/wzaidev/gooq/message"
)

type opsFakeClient struct {
	*fakeClient
	downloadURL  string
	mu           sync.Mutex
	groupNames   []string
	memberCards  []string
	memberMutes  []int32
	memberAdmins []bool
	wholeMutes   []bool
	groupNudges  []string
	friendNudges []string
	renewCalls   int
	maintenance  client.SessionMaintenanceStatus
}

func (o *opsFakeClient) GetDownloadURL(ctx context.Context, resourceID string) (string, error) {
	if o.downloadURL == "" {
		return "", errors.New("not found")
	}
	return o.downloadURL, nil
}
func (o *opsFakeClient) SetGroupName(ctx context.Context, groupUin int64, groupName string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.groupNames = append(o.groupNames, groupName)
	return nil
}
func (o *opsFakeClient) SetMemberCard(ctx context.Context, groupUin, memberUin int64, card string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.memberCards = append(o.memberCards, card)
	return nil
}
func (o *opsFakeClient) SetMemberMute(ctx context.Context, groupUin, memberUin int64, duration int32) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.memberMutes = append(o.memberMutes, duration)
	return nil
}
func (o *opsFakeClient) SetMemberAdmin(ctx context.Context, groupUin, memberUin int64, isAdmin bool) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.memberAdmins = append(o.memberAdmins, isAdmin)
	return nil
}
func (o *opsFakeClient) SetGroupWholeMute(ctx context.Context, groupUin int64, isMute bool) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.wholeMutes = append(o.wholeMutes, isMute)
	return nil
}
func (o *opsFakeClient) SendGroupNudge(ctx context.Context, groupUin, targetUin int64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.groupNudges = append(o.groupNudges, "g")
	return nil
}
func (o *opsFakeClient) SendFriendNudge(ctx context.Context, friendUin int64, isSelf bool) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.friendNudges = append(o.friendNudges, "f")
	return nil
}
func (o *opsFakeClient) RenewSession(ctx context.Context, options ...client.RenewOptions) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.renewCalls++
	return nil
}
func (o *opsFakeClient) SessionMaintenanceStatus() client.SessionMaintenanceStatus {
	return o.maintenance
}

func TestGooqMediaDownloadAttachAndAPI(t *testing.T) {
	payload := []byte("gooq media bytes")
	var mu sync.Mutex
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		if r.URL.Path == "/big" {
			_, _ = w.Write([]byte(strings.Repeat("x", 2048)))
			return
		}
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	dir := filepath.Join(t.TempDir(), "media")
	cfg := InstanceConfig{Name: "qq", Uin: 12345, DownloadInboundMedia: true, MediaDir: dir, MaxMediaBytes: 1024}
	adapter := newPluginAdapter()
	conn := newGooqConn(cfg, adapter)
	ops := &opsFakeClient{fakeClient: &fakeClient{uin: 12345, loggedIn: true}, downloadURL: srv.URL + "/media"}
	conn.mu.Lock()
	conn.cli = ops
	conn.online = true
	conn.botID = "12345"
	conn.mu.Unlock()

	msg := &gooqmessage.BotIncomingMessage{
		Scene: gooqmessage.MessageSceneGroup, PeerUIN: 999, SenderUIN: 2000, Sequence: 5, Timestamp: 1710000000,
		ExtraInfo: &gooqmessage.ExtraInfo{Role: gooqmessage.GroupMemberRoleAdmin},
		Segments:  []gooqmessage.IncomingSegment{&gooqmessage.IncomingImage{FileID: "img-res", Width: 10, Height: 10}},
	}
	ev := convertMessageEvent(event.MessageReceiveEvent{Message: msg}, "12345", 1710000000)
	if ev == nil {
		t.Fatal("nil event")
	}
	conn.attachInboundMedia(context.Background(), ops, ev)
	seg := ev.Message.Segments[0]
	if seg.Type != "image" || seg.Attach == nil || string(seg.Attach.Data) != string(payload) || seg.Attach.Mime != "image/png" || seg.Data["downloaded"] != "true" {
		t.Fatalf("media not attached: %+v attach=%+v", seg, seg.Attach)
	}
	if seg.Attach.File == "" {
		t.Fatalf("media file not saved")
	}
	saved, err := os.ReadFile(seg.Attach.File)
	if err != nil || string(saved) != string(payload) {
		t.Fatalf("saved file: %v", err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(seg.Attach.File); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("media perm = %v", info.Mode().Perm())
		}
	}

	res, err := conn.apiCall("download_media", map[string]any{"resource_id": "img-res"})
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["ok"] != true || m["size"] != len(payload) || m["mime"] != "image/png" || m["data_base64"] != base64.StdEncoding.EncodeToString(payload) {
		t.Fatalf("bad download_media result: %+v", m)
	}
	// oversized download rejected
	ops.downloadURL = srv.URL + "/big"
	if _, err := conn.apiCall("download_media", map[string]any{"resource_id": "img-res"}); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected size error, got %v", err)
	}
	// direct URL download
	ops.downloadURL = ""
	if res, err := conn.apiCall("download_media", map[string]any{"url": srv.URL + "/media", "name": "x.png"}); err != nil || res.(map[string]any)["size"] != len(payload) {
		t.Fatalf("direct url download: %v %+v", err, res)
	}
}

func TestGooqGroupOpsNudgeRenewAndStatus(t *testing.T) {
	cfg := InstanceConfig{Name: "qq", Uin: 12345, MaxMediaBytes: 2048}
	conn := newGooqConn(cfg, newPluginAdapter())
	ops := &opsFakeClient{fakeClient: &fakeClient{uin: 12345, loggedIn: true}, maintenance: client.SessionMaintenanceStatus{Enabled: true, Busy: true, Successes: 3}}
	conn.mu.Lock()
	conn.cli = ops
	conn.online = true
	conn.botID = "12345"
	conn.reconnectAttempts = 2
	conn.lastError = "boom"
	conn.mu.Unlock()

	calls := []struct {
		action string
		params map[string]any
	}{
		{"set_group_name", map[string]any{"group_id": "100", "name": "NewGroup"}},
		{"set_member_card", map[string]any{"group_id": "100", "user_id": "200", "card": "Card"}},
		{"set_member_mute", map[string]any{"group_id": "100", "user_id": "200", "duration_seconds": 600}},
		{"set_member_admin", map[string]any{"group_id": "100", "user_id": "200", "admin": true}},
		{"set_group_whole_mute", map[string]any{"group_id": "100", "mute": true}},
		{"send_nudge", map[string]any{"group_id": "100", "target_id": "200"}},
		{"friend_poke", map[string]any{"user_id": "300"}},
		{"renew_session", map[string]any{}},
	}
	for _, tc := range calls {
		res, err := conn.apiCall(tc.action, tc.params)
		if err != nil || res.(map[string]any)["ok"] != true {
			t.Fatalf("%s: %v %+v", tc.action, err, res)
		}
	}
	if len(ops.groupNames) != 1 || ops.groupNames[0] != "NewGroup" ||
		len(ops.memberCards) != 1 || ops.memberCards[0] != "Card" ||
		len(ops.memberMutes) != 1 || ops.memberMutes[0] != 600 ||
		len(ops.memberAdmins) != 1 || !ops.memberAdmins[0] ||
		len(ops.wholeMutes) != 1 || !ops.wholeMutes[0] ||
		len(ops.groupNudges) != 1 || len(ops.friendNudges) != 1 || ops.renewCalls != 1 {
		t.Fatalf("ops calls not recorded: %+v", ops)
	}
	if _, err := conn.apiCall("set_member_mute", map[string]any{"group_id": "bad", "user_id": "200"}); err == nil {
		t.Fatal("bad group_id should fail")
	}
	status := conn.statusMap(ops)
	if status["reconnect_attempts"] != 2 || status["last_error"] != "boom" || status["session_renewal_enabled"] != true ||
		status["session_renewal_busy"] != true || status["session_renewal_successes"] != uint64(3) || status["max_media_bytes"] != int64(2048) {
		t.Fatalf("bad status: %+v", status)
	}
}

func TestGooqNewEventConversionsAndBackoff(t *testing.T) {
	if ev := convertGroupMuteEvent(event.GroupMuteEvent{GroupUIN: 1, UserUIN: 2, OperatorUIN: 3, Duration: 60}); ev == nil || ev.NoticeType != "group.mute" || ev.SubType != "mute" || ev.Comment != "60" {
		t.Fatalf("group mute: %+v", ev)
	}
	if ev := convertGroupWholeMuteEvent(event.GroupWholeMuteEvent{GroupUIN: 1, OperatorUIN: 3, IsMute: true}); ev == nil || ev.NoticeType != "group.whole_mute" || ev.SubType != "on" {
		t.Fatalf("whole mute: %+v", ev)
	}
	if ev := convertGroupInvitedJoinRequestEvent(event.GroupInvitedJoinRequestEvent{GroupUIN: 1, NotificationSeq: 9, InitiatorUIN: 2, TargetUserUIN: 4}); ev == nil || ev.Kind != "request" || ev.Type != "request.group.invite" || ev.Flag != "9" {
		t.Fatalf("invited join: %+v", ev)
	}
	if ev := convertGroupInvitationEvent(event.GroupInvitationEvent{GroupUIN: 1, InvitationSeq: 8, InitiatorUIN: 2}); ev == nil || ev.Type != "request.group.invitation" {
		t.Fatalf("invitation: %+v", ev)
	}
	if ev := convertFriendFileUploadEvent(event.FriendFileUploadEvent{UserUIN: 2, FileID: "f1", FileName: "a.txt", FileSize: 10}); ev == nil || ev.NoticeType != "friend.file_upload" || ev.Comment != "a.txt" {
		t.Fatalf("file upload: %+v", ev)
	}
	if ev := convertFriendFileUploadEvent(event.FriendFileUploadEvent{UserUIN: 2, IsSelf: true}); ev != nil {
		t.Fatalf("self file upload should drop: %+v", ev)
	}
	if ev := convertFriendDeletedEvent(event.FriendDeletedEvent{UserUIN: 2}); ev == nil || ev.NoticeType != "friend.deleted" {
		t.Fatalf("friend deleted: %+v", ev)
	}
	if ev := convertPinChangedEvent(event.PinChangedEvent{Scene: gooqmessage.MessageSceneGroup, PeerUIN: 1, IsPinned: true}); ev == nil || ev.Type != "notice.group.pin" || ev.SubType != "pinned" {
		t.Fatalf("pin: %+v", ev)
	}
	if ev := convertFriendDNDEvent(event.FriendDoNotDisturbChangeEvent{UserUIN: 2, IsDoNotDisturb: true}); ev == nil || ev.NoticeType != "friend.dnd" || ev.SubType != "on" {
		t.Fatalf("dnd: %+v", ev)
	}
	base := 3 * time.Second
	maxWait := 30 * time.Second
	got := reconnectBackoff(0, base, maxWait)
	if got != base {
		t.Fatalf("backoff base = %v", got)
	}
	cur := got
	for i := 0; i < 8; i++ {
		cur = reconnectBackoff(cur, base, maxWait)
		if cur > maxWait {
			t.Fatalf("backoff exceeded cap: %v", cur)
		}
	}
	if cur != maxWait {
		t.Fatalf("backoff should cap at %v, got %v", maxWait, cur)
	}
	// config validation for media limits
	if _, err := parseConfigPayload(string(testConfigJSON(map[string]any{"name": "main", "uin": 123, "sign_url": "http://x", "max_media_bytes": 10}))); err == nil {
		t.Fatal("small max_media_bytes should fail")
	}
	if _, err := parseConfigPayload(`{"instances":[{"name":"main","uin":123,"sign_url":"http://x","max_media_bytes":2048,"download_inbound_media":true}]}`); err != nil {
		t.Fatalf("valid media config rejected: %v", err)
	}
}
