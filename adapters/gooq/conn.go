package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	gooq "github.com/wzaidev/gooq"
	"github.com/wzaidev/gooq/client"
	loginservice "github.com/wzaidev/gooq/client/login"
	"github.com/wzaidev/gooq/common"
	"github.com/wzaidev/gooq/common/sign"
	"github.com/wzaidev/gooq/event"
	"github.com/wzaidev/gooq/message"
)

// pcClient is the subset of gooq's PCClient used by the adapter, injectable
// for tests so no real network login is involved.
type pcClient interface {
	Start() error
	Login(ctx context.Context, options ...client.LoginOptions) error
	Offline(ctx context.Context) error
	Close(ctx context.Context) error
	UIN() (int64, error)
	IsLoggedIn() bool

	SendGroupMessage(ctx context.Context, groupUin int64, segments []message.OutgoingSegment, options client.MessageSendOptions) (message.BotOutgoingMessageResult, error)
	SendFriendMessage(ctx context.Context, friendUin int64, segments []message.OutgoingSegment, options client.MessageSendOptions) (message.BotOutgoingMessageResult, error)
	RecallGroupMessage(ctx context.Context, groupUin, sequence int64) error
	RecallFriendMessage(ctx context.Context, friendUin, sequence int64) error

	setExpectedUIN(expectedUIN int64) error
	configurePersistence(boundAppInfo *common.AppInfo, persist func(loginservice.SessionSnapshot) error) error
}

type realPCClient struct {
	*client.PCClient
}

func (r realPCClient) setExpectedUIN(expectedUIN int64) error {
	if r.PCClient == nil || r.PCClient.LoginClient == nil {
		return errors.New("gooq: client has no login controller")
	}
	return r.PCClient.LoginClient.SetExpectedUIN(expectedUIN)
}

func (r realPCClient) configurePersistence(boundAppInfo *common.AppInfo, persist func(loginservice.SessionSnapshot) error) error {
	if r.PCClient == nil || r.PCClient.LoginClient == nil {
		return errors.New("gooq: client has no login controller")
	}
	return r.PCClient.LoginClient.ConfigureSessionPersistence(boundAppInfo, persist)
}

type clientFactory func(
	ctx context.Context,
	cfg InstanceConfig,
	appInfo common.AppInfo,
	session *common.SessionStore,
	signer sign.SignProvider,
	options client.PCOptions,
) (pcClient, error)

func defaultClientFactory(
	ctx context.Context,
	_ InstanceConfig,
	appInfo common.AppInfo,
	session *common.SessionStore,
	signer sign.SignProvider,
	options client.PCOptions,
) (pcClient, error) {
	bot, err := gooq.NewPC(ctx, appInfo, session, signer, options)
	if err != nil {
		return nil, err
	}
	return realPCClient{PCClient: bot}, nil
}

type gooqConn struct {
	cfg     InstanceConfig
	adapter *pluginAdapter
	factory clientFactory

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	stopOnce   sync.Once
	stopReason string

	mu                sync.Mutex
	cli               pcClient
	online            bool
	botID             string
	qrURL             string
	targets           map[string]MessageTarget
	lastError         string
	reconnectAttempts int
	lastConnectedAt   time.Time
}

func newGooqConn(cfg InstanceConfig, adapter *pluginAdapter) *gooqConn {
	ctx, cancel := context.WithCancel(context.Background())
	factory := adapter.clientFactory()
	return &gooqConn{
		cfg:     cfg,
		adapter: adapter,
		factory: factory,
		ctx:     ctx,
		cancel:  cancel,
		done:    make(chan struct{}),
	}
}

func (c *gooqConn) logf(level, format string, args ...any) {
	msg := fmt.Sprintf("gooq [%s] uin=%d", c.cfg.Name, c.cfg.Uin)
	if level != "" {
		msg += " " + level
	}
	msg += ": " + fmt.Sprintf(format, args...)
	c.adapter.emitLog(msg)
}

func (c *gooqConn) setQRURL(url string) {
	c.mu.Lock()
	c.qrURL = url
	c.mu.Unlock()
}

func (c *gooqConn) activeBotID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.botID
}

func (c *gooqConn) matchesBotID(id string) bool {
	c.mu.Lock()
	active := c.botID
	c.mu.Unlock()
	if active != "" && active == id {
		return true
	}
	return strconv.FormatInt(c.cfg.Uin, 10) == id
}

func (c *gooqConn) markOffline(reason string) {
	c.mu.Lock()
	wasOnline := c.online
	botID := c.botID
	c.online = false
	c.botID = ""
	c.mu.Unlock()
	if wasOnline && botID != "" {
		c.adapter.emitBotDisconnected(botID, reason)
	}
}

// run keeps retrying login (when reconnect is enabled) until Stop cancels the
// instance context. Login errors are logged and never crash the host.
func (c *gooqConn) lastConnected() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastConnectedAt
}

func (c *gooqConn) noteRunError(err error) {
	c.mu.Lock()
	if err != nil {
		c.lastError = err.Error()
	}
	c.reconnectAttempts++
	c.mu.Unlock()
}

func (c *gooqConn) run() {
	defer close(c.done)
	base := time.Duration(c.cfg.reconnectInterval()) * time.Second
	if base <= 0 {
		base = 3 * time.Second
	}
	maxWait := time.Duration(c.cfg.reconnectMaxInterval()) * time.Second
	if maxWait < base {
		maxWait = base
	}
	backoff := base
	for {
		prevConnected := c.lastConnected()
		err := c.runOnce()
		if c.ctx.Err() != nil {
			if err != nil {
				c.logf("debug", "connection stopped: %v", err)
			}
			return
		}
		if err != nil {
			c.logf("error", "login/session failed: %v", err)
		}
		c.markOffline("connection closed")
		if !c.cfg.reconnectEnabled() {
			return
		}
		if c.lastConnected().After(prevConnected) {
			backoff = base
		}
		wait := backoff
		c.noteRunError(err)
		c.logf("info", "reconnect scheduled after %s", wait.String())
		timer := time.NewTimer(wait)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = reconnectBackoff(backoff, base, maxWait)
	}
}

func (c *gooqConn) stop(reason string) {
	c.stopOnce.Do(func() {
		c.mu.Lock()
		c.stopReason = reason
		c.mu.Unlock()
		c.cancel()
		select {
		case <-c.done:
		case <-time.After(5 * time.Second):
			c.logf("warn", "stop timed out waiting for connection goroutine")
		}
	})
	c.markOffline(reason)
}

func (c *gooqConn) runOnce() error {
	cfg := c.cfg
	info, err := appInfoForProfile(cfg.App)
	if err != nil {
		return err
	}
	path := c.adapter.resolveSessionPath(cfg)
	session, err := loadSession(path, cfg.DeviceName)
	if err != nil {
		return fmt.Errorf("gooq: load session %s: %w", path, err)
	}
	expectedUIN := cfg.Uin
	if expectedUIN == 0 {
		expectedUIN = session.UIN
	}
	if expectedUIN == 0 {
		return errors.New("gooq: uin is required for a fresh session")
	}
	if err := session.ValidateExpectedUIN(expectedUIN); err != nil {
		return fmt.Errorf("gooq: session account mismatch: %w", err)
	}
	token, err := resolveSignToken(cfg)
	if err != nil {
		return err
	}
	signer, err := buildSigner(cfg, info, session, expectedUIN, token)
	if err != nil {
		return fmt.Errorf("gooq: signer: %w", err)
	}
	boundAppInfo, err := loadBoundAppInfo(appInfoSidecarPath(path))
	if err != nil {
		return fmt.Errorf("gooq: load appinfo sidecar: %w", err)
	}
	if err := validateBoundAppInfo(boundAppInfo, info); err != nil {
		return err
	}

	var saveMu sync.Mutex
	var saveErr error
	recordSave := func() {
		saveMu.Lock()
		defer saveMu.Unlock()
		if err := saveSession(path, session); err != nil {
			if saveErr == nil {
				saveErr = err
			}
			c.logf("error", "save session failed: %v", err)
		}
	}
	persist := func(snapshot loginservice.SessionSnapshot) error {
		if snapshot.Session == nil {
			return errors.New("gooq: cannot persist a nil session snapshot")
		}
		if err := saveAppInfo(appInfoSidecarPath(path), snapshot.AppInfo); err != nil {
			return err
		}
		saveMu.Lock()
		if saveErr != nil {
			err := saveErr
			saveMu.Unlock()
			return err
		}
		saveMu.Unlock()
		return saveSession(path, snapshot.Session)
	}

	offlineCh := make(chan string, 1)
	signalOffline := func(reason string) {
		select {
		case offlineCh <- reason:
		default:
		}
	}

	onEvent := func(value event.Event) {
		switch e := value.(type) {
		case event.QRCodeGeneratedEvent:
			c.setQRURL(e.URL)
			c.logf("warn", "please scan the QR code with QQ: %s", e.URL)
		case event.QRCodeStateQueryEvent:
			c.logf("info", "QR code state: %v", e.State)
		case event.BotOfflineEvent:
			reason := e.Reason
			if reason == "" {
				reason = e.Message
			}
			c.logf("warn", "bot offline: %s", reason)
			signalOffline(reason)
		case event.SessionStoreUpdatedEvent:
			recordSave()
		case event.MessageReceiveEvent:
			c.handleMessageEvent(e)
		case event.MessageRecallEvent:
			c.dispatchConverted(convertRecallEvent(e))
		case event.GroupNudgeEvent:
			c.dispatchConverted(convertGroupNudgeEvent(e))
		case event.FriendNudgeEvent:
			c.dispatchConverted(convertFriendNudgeEvent(e))
		case event.GroupMemberIncreaseEvent:
			c.dispatchConverted(convertGroupMemberIncreaseEvent(e))
		case event.GroupMemberDecreaseEvent:
			c.dispatchConverted(convertGroupMemberDecreaseEvent(e))
		case event.GroupAdminChangeEvent:
			c.dispatchConverted(convertGroupAdminChangeEvent(e))
		case event.GroupDisbandEvent:
			c.dispatchConverted(convertGroupDisbandEvent(e))
		case event.GroupNameChangeEvent:
			c.dispatchConverted(convertGroupNameChangeEvent(e))
		case event.GroupMessageReactionEvent:
			c.dispatchConverted(convertGroupReactionEvent(e))
		case event.GroupMuteEvent:
			c.dispatchConverted(convertGroupMuteEvent(e))
		case event.GroupWholeMuteEvent:
			c.dispatchConverted(convertGroupWholeMuteEvent(e))
		case event.FriendRequestEvent:
			c.dispatchConverted(convertFriendRequestEvent(e))
		case event.GroupJoinRequestEvent:
			c.dispatchConverted(convertGroupJoinRequestEvent(e))
		case event.GroupInvitedJoinRequestEvent:
			c.dispatchConverted(convertGroupInvitedJoinRequestEvent(e))
		case event.GroupInvitationEvent:
			c.dispatchConverted(convertGroupInvitationEvent(e))
		case event.FriendFileUploadEvent:
			c.dispatchConverted(convertFriendFileUploadEvent(e))
		case event.FriendDeletedEvent:
			c.dispatchConverted(convertFriendDeletedEvent(e))
		case event.PinChangedEvent:
			c.dispatchConverted(convertPinChangedEvent(e))
		case event.FriendDoNotDisturbChangeEvent:
			c.dispatchConverted(convertFriendDNDEvent(e))
		}
	}

	maintenance := client.SessionMaintenanceOptions{
		Enabled:             cfg.SessionRenewal,
		Interval:            secondsDuration(cfg.RenewalIntervalSeconds),
		Jitter:              secondsDuration(cfg.RenewalJitterSeconds),
		DrainTimeout:        secondsDuration(cfg.RenewalDrainTimeoutSeconds),
		RenewalTimeout:      secondsDuration(cfg.RenewalTimeoutSeconds),
		VerificationTimeout: secondsDuration(cfg.VerificationTimeoutSeconds),
	}
	opts := client.PCOptions{
		OnEvent:            onEvent,
		SessionMaintenance: maintenance,
		RenewalTimeout:     secondsDuration(cfg.RenewalTimeoutSeconds),
		OnSessionMaintenanceError: func(err error) {
			reason := maintenanceErrorReason(err)
			c.logf("error", "session maintenance failed: %v (reason=%s)", err, reason)
			signalOffline(reason)
		},
	}
	cli, err := c.factory(c.ctx, cfg, info, session, signer, opts)
	if err != nil {
		return fmt.Errorf("gooq: create client: %w", err)
	}
	if err := cli.setExpectedUIN(expectedUIN); err != nil {
		closeClient(cli)
		return fmt.Errorf("gooq: set expected uin: %w", err)
	}
	if err := cli.configurePersistence(boundAppInfo, persist); err != nil {
		closeClient(cli)
		return fmt.Errorf("gooq: configure session persistence: %w", err)
	}
	c.mu.Lock()
	c.cli = cli
	c.mu.Unlock()
	if c.ctx.Err() != nil {
		closeClient(cli)
		c.clearClient(cli)
		return nil
	}
	if err := cli.Start(); err != nil {
		closeClient(cli)
		c.clearClient(cli)
		return fmt.Errorf("gooq: start transport: %w", err)
	}
	loginErr := cli.Login(c.ctx, client.LoginOptions{PreloadContacts: cfg.Preload, ExpectedUIN: expectedUIN})
	if loginErr != nil {
		closeClient(cli)
		c.clearClient(cli)
		return fmt.Errorf("gooq: login: %w", loginErr)
	}
	recordSave()
	saveMu.Lock()
	persistErr := saveErr
	saveMu.Unlock()
	if persistErr != nil {
		closeClient(cli)
		c.clearClient(cli)
		return fmt.Errorf("gooq: persist session: %w", persistErr)
	}
	if c.ctx.Err() != nil {
		c.finishConnection(cli, "stopped")
		return nil
	}

	c.attachConnection(cli, expectedUIN)

	var reason string
	select {
	case <-c.ctx.Done():
		reason = "stopped"
		c.mu.Lock()
		if c.stopReason != "" {
			reason = c.stopReason
		}
		c.mu.Unlock()
	case reason = <-offlineCh:
	}
	c.finishConnection(cli, reason)
	if reason != "" && reason != "stopped" && c.ctx.Err() == nil {
		return fmt.Errorf("gooq: offline: %s", reason)
	}
	return nil
}

func (c *gooqConn) clearClient(cli pcClient) {
	c.mu.Lock()
	if c.cli == cli {
		c.cli = nil
	}
	c.mu.Unlock()
}

func (c *gooqConn) attachConnection(cli pcClient, fallbackUIN int64) {
	uin := fallbackUIN
	if u, err := cli.UIN(); err == nil && u != 0 {
		uin = u
	}
	botID := strconv.FormatInt(uin, 10)
	c.mu.Lock()
	c.cli = cli
	c.online = true
	c.botID = botID
	c.lastConnectedAt = time.Now()
	c.lastError = ""
	c.mu.Unlock()
	c.adapter.emitBotConnected(botID, uin)
	c.logf("info", "bot online app=%s", c.cfg.App)
}

func (c *gooqConn) finishConnection(cli pcClient, reason string) {
	c.mu.Lock()
	botID := c.botID
	wasOnline := c.online
	c.botID = ""
	c.online = false
	if c.cli == cli {
		c.cli = nil
	}
	c.mu.Unlock()

	if wasOnline && botID != "" {
		c.adapter.emitBotDisconnected(botID, reason)
	}
	if cli != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := cli.Offline(ctx); err != nil && c.ctx.Err() == nil {
			c.logf("warn", "offline failed: %v", err)
		}
		if c.ctx.Err() != nil {
			if err := cli.Close(ctx); err != nil {
				c.logf("debug", "close failed: %v", err)
			}
		}
		cancel()
	}
}

func closeClient(cli pcClient) {
	if cli == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = cli.Close(ctx)
}

func (c *gooqConn) handleMessageEvent(e event.MessageReceiveEvent) {
	botID := c.activeBotID()
	if botID == "" || e.Message == nil {
		return
	}
	ev := convertMessageEvent(e, botID, time.Now().Unix())
	if ev == nil {
		return
	}
	// Drop self-mirrored messages even before host echo suppression.
	if isSelfMessage(ev, botID) {
		return
	}
	target := MessageTarget{Type: ev.MessageType, UserID: ev.UserID, GroupID: ev.GroupID}
	if ev.MessageType == "private" {
		target.UserID = ev.UserID
	}
	if c.cfg.DownloadInboundMedia {
		c.attachInboundMedia(context.Background(), c.currentClient(), ev)
	}
	c.rememberTarget(ev.MessageID, target)
	c.adapter.emitEvent(*ev)
}

func (c *gooqConn) dispatchConverted(ev *EventPayload) {
	if ev == nil {
		return
	}
	botID := c.activeBotID()
	if botID == "" {
		return
	}
	ev.BotID = botID
	c.adapter.emitEvent(*ev)
}

func (c *gooqConn) rememberTarget(messageID string, target MessageTarget) {
	if strings.TrimSpace(messageID) == "" {
		return
	}
	c.mu.Lock()
	if c.targets == nil {
		c.targets = make(map[string]MessageTarget)
	}
	if len(c.targets) >= 1024 {
		c.targets = make(map[string]MessageTarget)
	}
	c.targets[messageID] = target
	c.mu.Unlock()
}

func (c *gooqConn) lookupTarget(messageID string) (MessageTarget, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.targets[strings.TrimSpace(messageID)]
	return t, ok
}

func (c *gooqConn) send(target MessageTarget, m *Message) (*SentMessage, error) {
	c.mu.Lock()
	cli := c.cli
	c.mu.Unlock()
	sent, err := sendMessage(context.Background(), cli, target, m)
	if err == nil && sent != nil {
		t := target
		if t.Type == "" {
			if t.GroupID != "" {
				t.Type = "group"
			} else {
				t.Type = "private"
			}
		}
		c.rememberTarget(sent.MessageID, t)
	}
	return sent, err
}

func (c *gooqConn) statusMap(cli pcClient) map[string]any {
	uin := c.cfg.Uin
	online := false
	if cli != nil {
		if u, err := cli.UIN(); err == nil && u != 0 {
			uin = u
		}
		online = cli.IsLoggedIn()
	}
	c.mu.Lock()
	if c.online {
		online = true
	}
	qrURL := c.qrURL
	c.mu.Unlock()
	status := map[string]any{
		"online":      online,
		"connected":   online,
		"uin":         uin,
		"protocol":    "gooq",
		"app":         c.cfg.App,
		"sign_format": c.cfg.SignFormat,
		"sign_url":    c.cfg.SignURL,
		"instance":    c.cfg.Name,
	}
	if qrURL != "" {
		status["qr_url"] = qrURL
	}
	c.mu.Lock()
	status["reconnect_attempts"] = c.reconnectAttempts
	if c.lastError != "" {
		status["last_error"] = c.lastError
	}
	if !c.lastConnectedAt.IsZero() {
		status["last_connected_at"] = c.lastConnectedAt.Unix()
	}
	c.mu.Unlock()
	status["max_media_bytes"] = c.cfg.maxMediaBytes()
	if p, ok := cli.(maintenanceStatusProvider); ok {
		ms := p.SessionMaintenanceStatus()
		status["session_renewal_enabled"] = ms.Enabled
		status["session_renewal_phase"] = string(ms.Phase)
		status["session_renewal_successes"] = ms.Successes
		status["session_renewal_busy"] = ms.Busy
	}
	return status
}

func (c *gooqConn) apiCall(action string, params map[string]any) (any, error) {
	c.mu.Lock()
	cli := c.cli
	c.mu.Unlock()
	action = strings.TrimSpace(action)
	if res, err := c.apiGroupsAndMedia(action, params, cli); res != nil || err != nil {
		return res, err
	}
	switch action {
	case "delete_msg":
		msgID := toStr(params["message_id"])
		groupID := toStr(params["group_id"])
		userID := toStr(params["user_id"])
		if groupID == "" && userID == "" {
			if t, ok := c.lookupTarget(msgID); ok {
				groupID, userID = t.GroupID, t.UserID
			}
		}
		if err := recallMessage(context.Background(), cli, msgID, groupID, userID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	case "get_login_info":
		uin := c.cfg.Uin
		if cli != nil {
			if u, err := cli.UIN(); err == nil && u != 0 {
				uin = u
			}
		}
		return map[string]any{"user_id": uin, "uin": uin, "nickname": ""}, nil
	case "get_status", "bot.status":
		return c.statusMap(cli), nil
	default:
		return nil, fmt.Errorf("gooq: api %s not supported", action)
	}
}

func secondsDuration(seconds int64) time.Duration {
	if seconds <= 0 {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

func maintenanceErrorReason(err error) string {
	var maintenanceErr *client.SessionMaintenanceError
	if errors.As(err, &maintenanceErr) && maintenanceErr.Code != "" {
		return maintenanceErr.Code
	}
	return "SESSION_MAINTENANCE_FAILED"
}

// ---- app profile / signer / token ----

func appInfoForProfile(name string) (common.AppInfo, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", profileLinux39038, "linux-39038":
		return common.AppInfoLinux39038, nil
	case profileLinux46494:
		return common.AppInfoLinux46494, nil
	case profileLinux54395:
		return common.AppInfoLinux54395, nil
	case "mac", "macos", "mac-52892":
		return common.AppInfoMac52892, nil
	case profileMac52194:
		return common.AppInfoMac52194, nil
	default:
		return common.AppInfo{}, fmt.Errorf("gooq: unknown PC application profile %q", name)
	}
}

func buildSigner(cfg InstanceConfig, info common.AppInfo, session *common.SessionStore, expectedUIN int64, token string) (sign.SignProvider, error) {
	if session == nil {
		return nil, errors.New("sign: session is required")
	}
	if err := session.ValidateExpectedUIN(expectedUIN); err != nil {
		return nil, err
	}
	qua, err := client.QUA(info)
	if err != nil {
		return nil, err
	}
	format := strings.ToLower(strings.TrimSpace(cfg.SignFormat))
	if format == "" {
		format = formatGooqV1
	}
	switch format {
	case formatGooqV1:
		if token == "" {
			return nil, fmt.Errorf("sign: %s format requires a bearer token from sign_token, sign_token_file, or env", format)
		}
		return loginservice.NewDynamicSignProvider(session, expectedUIN, func(uin int64, guid string) (sign.SignProvider, error) {
			return sign.NewGooqSignerProvider(cfg.SignURL, token, uin, guid, qua)
		})
	case formatCompatV2:
		return loginservice.NewDynamicSignProvider(session, expectedUIN, func(uin int64, guid string) (sign.SignProvider, error) {
			return sign.NewLagrangeUrlSignProvider(cfg.SignURL, token, uin, guid, qua)
		})
	case formatLegacy:
		if token == "" {
			return nil, fmt.Errorf("sign: %s format requires a bearer token from sign_token, sign_token_file, or env", format)
		}
		return sign.NewAuthenticatedLegacySignProvider(cfg.SignURL, token, info.CurrentVersion, qua)
	default:
		return nil, fmt.Errorf("sign: format must be gooq-v1, compat-v2, or legacy (got %q)", cfg.SignFormat)
	}
}

func resolveSignToken(cfg InstanceConfig) (string, error) {
	if token := strings.TrimSpace(cfg.SignToken); token != "" {
		return token, nil
	}
	if filePath := strings.TrimSpace(cfg.SignTokenFile); filePath != "" {
		file, err := os.Open(filePath)
		if err != nil {
			return "", fmt.Errorf("sign: open token file: %w", err)
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, 4097))
		if err != nil {
			return "", errors.New("sign: read token file failed")
		}
		if len(data) > 4096 {
			return "", errors.New("sign: token file exceeds 4096 bytes")
		}
		token := strings.TrimSpace(string(data))
		if token == "" {
			return "", errors.New("sign: token file is empty")
		}
		return token, nil
	}
	env := strings.TrimSpace(cfg.SignTokenEnv)
	if env == "" {
		env = defaultSignTokenEnv
	}
	return strings.TrimSpace(os.Getenv(env)), nil
}

// ---- session persistence (mirrors cmd/gooq) ----

func loadSession(path string, deviceNames ...string) (*common.SessionStore, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if len(deviceNames) > 1 {
			return nil, errors.New("client: multiple fresh-session device names")
		}
		deviceName := ""
		if len(deviceNames) == 1 {
			deviceName = deviceNames[0]
		}
		return common.EmptySessionStoreWithOptions(common.EmptySessionOptions{DeviceName: deviceName})
	}
	if err != nil {
		return nil, err
	}
	return common.SessionStoreFromJSON(string(data))
}

func saveSession(path string, session *common.SessionStore) error {
	if session == nil {
		return errors.New("gooq: nil session")
	}
	encoded, err := session.ToJSON()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writePrivateFile(path, []byte(encoded))
}

func appInfoSidecarPath(sessionPath string) string { return sessionPath + ".appinfo.json" }

func loadBoundAppInfo(path string) (*common.AppInfo, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	info, err := common.AppInfoFromJSON(string(data))
	if err != nil {
		return nil, err
	}
	return &info, nil
}

func validateBoundAppInfo(bound *common.AppInfo, requested common.AppInfo) error {
	if err := common.ValidateAppInfoBinding(bound, requested); err != nil {
		return fmt.Errorf("gooq: session AppInfo profile mismatch: %w", err)
	}
	return nil
}

func saveAppInfo(path string, info common.AppInfo) error {
	encoded, err := info.ToJSON()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writePrivateFile(path, []byte(encoded))
}

func writePrivateFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	temporary := path + ".tmp"
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	removeTemporary := true
	defer func() {
		if removeTemporary {
			_ = os.Remove(temporary)
		}
	}()
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}
	removeTemporary = false
	return nil
}
