package main

import (
	"context"
	"fmt"
	"log"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waCompanionReg"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/store/sqlstore"
	waTypes "go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"
)

type ActorInfo struct {
	UID  *string
	Name *string
	Role *int
}

type sentMetaEntry struct {
	UserID    string
	UserName  string
	UserRole  int
	CreatedAt time.Time
}

type OutletSession struct {
	kodeOutlet  string
	mu          sync.Mutex
	container   *sqlstore.Container
	client      *whatsmeow.Client
	status      string
	waJID       string
	waPhone     string
	waPushName  string
	lastError   string
	qrActive    bool
	actorOnPair *ActorInfo
	rateMu      sync.Mutex
	sendWindow  []time.Time
}

type SessionManager struct {
	cfg      *Config
	supa     *SupabaseClient
	mu       sync.RWMutex
	sessions map[string]*OutletSession

	metaMu      sync.Mutex
	whmSentMeta map[string]sentMetaEntry

	rootCtx    context.Context
	rootCancel context.CancelFunc
}

func NewSessionManager(cfg *Config, supa *SupabaseClient) *SessionManager {
	ctx, cancel := context.WithCancel(context.Background())

	// Customize companion device label shown inside WhatsApp "Linked Devices"
	store.DeviceProps.Os = proto.String(cfg.DeviceOSName)
	store.DeviceProps.PlatformType = waCompanionReg.DeviceProps_CHROME.Enum()

	return &SessionManager{
		cfg:         cfg,
		supa:        supa,
		sessions:    make(map[string]*OutletSession),
		whmSentMeta: make(map[string]sentMetaEntry),
		rootCtx:     ctx,
		rootCancel:  cancel,
	}
}

func (m *SessionManager) dbPathForOutlet(kodeOutlet string) string {
	return filepath.Join(m.cfg.SessionsDir, kodeOutlet+".db")
}

func (m *SessionManager) getOrCreateSession(kodeOutlet string) *OutletSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess, ok := m.sessions[kodeOutlet]; ok {
		return sess
	}
	sess := &OutletSession{
		kodeOutlet: kodeOutlet,
		status:     "DISCONNECTED",
	}
	m.sessions[kodeOutlet] = sess
	return sess
}

func (m *SessionManager) RestoreExistingSessions() {
	entries, err := os.ReadDir(m.cfg.SessionsDir)
	if err != nil {
		log.Printf("[BRIDGE] read sessions dir error: %v", err)
		return
	}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".db") {
			continue
		}
		kodeOutlet := ValidateOutletCode(strings.TrimSuffix(entry.Name(), ".db"))
		if kodeOutlet == "" {
			continue
		}
		if err := m.initAndConnectIfPaired(kodeOutlet); err != nil {
			log.Printf("[BRIDGE] restore outlet %s warning: %v", kodeOutlet, err)
		}
	}

	go m.heartbeatLoop()
}

func (m *SessionManager) heartbeatLoop() {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-m.rootCtx.Done():
			return
		case <-ticker.C:
			m.mu.RLock()
			list := make([]*OutletSession, 0, len(m.sessions))
			for _, s := range m.sessions {
				list = append(list, s)
			}
			m.mu.RUnlock()

			for _, sess := range list {
				sess.mu.Lock()
				connected := sess.client != nil && sess.client.IsConnected() && sess.client.IsLoggedIn()
				sess.mu.Unlock()
				if connected {
					ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
					_ = m.supa.UpdateSessionHeartbeat(ctx, sess.kodeOutlet)
					cancel()
				}
			}

			// Prune old whmSentMeta entries older than 10 minutes
			m.metaMu.Lock()
			cutoff := time.Now().Add(-10 * time.Minute)
			for k, v := range m.whmSentMeta {
				if v.CreatedAt.Before(cutoff) {
					delete(m.whmSentMeta, k)
				}
			}
			m.metaMu.Unlock()
		}
	}
}

func (m *SessionManager) ActiveCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	count := 0
	for _, s := range m.sessions {
		s.mu.Lock()
		if s.client != nil && s.client.IsConnected() && s.client.IsLoggedIn() {
			count++
		}
		s.mu.Unlock()
	}
	return count
}

func (m *SessionManager) Shutdown() {
	m.rootCancel()
	m.mu.RLock()
	list := make([]*OutletSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.mu.RUnlock()

	for _, s := range list {
		s.mu.Lock()
		if s.client != nil {
			s.client.Disconnect()
		}
		if s.container != nil {
			_ = s.container.Close()
		}
		s.mu.Unlock()
	}
}

func (m *SessionManager) openClient(sess *OutletSession) (*whatsmeow.Client, error) {
	if sess.client != nil {
		return sess.client, nil
	}

	dbFile := m.dbPathForOutlet(sess.kodeOutlet)
	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)", dbFile)
	dbLog := waLog.Stdout("DB-"+sess.kodeOutlet, "WARN", true)
	container, err := sqlstore.New(m.rootCtx, "sqlite", dsn, dbLog)
	if err != nil {
		return nil, fmt.Errorf("sqlstore.New failed: %w", err)
	}

	deviceStore, err := container.GetFirstDevice(m.rootCtx)
	if err != nil {
		_ = container.Close()
		return nil, fmt.Errorf("GetFirstDevice failed: %w", err)
	}

	clientLog := waLog.Stdout("WA-"+sess.kodeOutlet, "WARN", true)
	client := whatsmeow.NewClient(deviceStore, clientLog)
	client.AddEventHandler(func(evt any) {
		m.handleWAEvent(sess, evt)
	})

	sess.container = container
	sess.client = client
	return client, nil
}

func (m *SessionManager) initAndConnectIfPaired(kodeOutlet string) error {
	sess := m.getOrCreateSession(kodeOutlet)
	sess.mu.Lock()
	defer sess.mu.Unlock()

	client, err := m.openClient(sess)
	if err != nil {
		return err
	}
	if client.Store.ID == nil {
		// Not paired yet; keep idle until Role 19 triggers connect/QR
		return nil
	}

	sess.status = "CONNECTING"
	if err := client.Connect(); err != nil {
		sess.status = "ERROR"
		sess.lastError = err.Error()
		_ = m.supa.UpsertSession(m.rootCtx, SessionPatch{
			KodeOutlet: kodeOutlet,
			Status:     "ERROR",
			LastError:  strPtr(err.Error()),
		})
		return err
	}

	log.Printf("[BRIDGE] restored paired session for outlet %s", kodeOutlet)
	return nil
}

func (m *SessionManager) ConnectForQR(kodeOutlet string, force bool, actor ActorInfo) (map[string]any, error) {
	sess := m.getOrCreateSession(kodeOutlet)
	sess.mu.Lock()

	client, err := m.openClient(sess)
	if err != nil {
		sess.mu.Unlock()
		return nil, err
	}

	sess.actorOnPair = &actor

	if client.Store.ID != nil {
		if !client.IsConnected() {
			sess.status = "CONNECTING"
			if err := client.Connect(); err != nil {
				sess.status = "ERROR"
				sess.lastError = err.Error()
				sess.mu.Unlock()
				return nil, err
			}
		}
		if client.IsLoggedIn() {
			jidStr := client.Store.ID.ToNonAD().String()
			phone := PhoneFromJID(client.Store.ID.ToNonAD())
			push := client.Store.PushName
			sess.status = "CONNECTED"
			sess.qrActive = false
			sess.waJID = jidStr
			sess.waPhone = phone
			sess.waPushName = push
			sess.mu.Unlock()
			return map[string]any{
				"kode_outlet":  kodeOutlet,
				"status":       "CONNECTED",
				"wa_jid":       jidStr,
				"wa_phone":     phone,
				"wa_push_name": push,
			}, nil
		}
		sess.mu.Unlock()
		return map[string]any{
			"kode_outlet": kodeOutlet,
			"status":      sess.status,
		}, nil
	}

	// Idempotency guard: if a QR pairing loop is already active for this outlet
	// and caller did not explicitly request force refresh, keep current QR intact.
	if !force && sess.qrActive && client.IsConnected() {
		sess.mu.Unlock()
		return map[string]any{
			"kode_outlet":    kodeOutlet,
			"status":         "QR_REQUIRED",
			"already_active": true,
			"message":        "QR pairing sudah aktif.",
		}, nil
	}

	// Fresh QR pairing: reset any lingering disconnected socket cleanly
	if client.IsConnected() {
		client.Disconnect()
	}

	qrChan, err := client.GetQRChannel(m.rootCtx)
	if err != nil {
		sess.mu.Unlock()
		return nil, fmt.Errorf("GetQRChannel failed: %w", err)
	}

	sess.status = "QR_REQUIRED"
	sess.qrActive = true
	_ = m.supa.UpsertSession(m.rootCtx, SessionPatch{
		KodeOutlet: kodeOutlet,
		Status:     "QR_REQUIRED",
		LastError:  nil,
	})

	if err := client.Connect(); err != nil {
		sess.status = "ERROR"
		sess.qrActive = false
		sess.lastError = err.Error()
		sess.mu.Unlock()
		_ = m.supa.UpsertSession(m.rootCtx, SessionPatch{
			KodeOutlet: kodeOutlet,
			Status:     "ERROR",
			LastError:  strPtr(err.Error()),
		})
		return nil, err
	}
	sess.mu.Unlock()

	// Consume QR channel asynchronously and push updates to Supabase crm_wa_session_qr
	go func() {
		defer func() {
			sess.mu.Lock()
			sess.qrActive = false
			sess.mu.Unlock()
		}()

		for evt := range qrChan {
			switch evt.Event {
			case "code":
				exp := time.Now().Add(evt.Timeout)
				if evt.Timeout <= 0 {
					exp = time.Now().Add(45 * time.Second)
				}
				ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
				if err := m.supa.UpsertSessionQR(ctx, kodeOutlet, evt.Code, exp); err != nil {
					log.Printf("[BRIDGE] upsert QR %s failed: %v", kodeOutlet, err)
				}
				cancel()
			case "success":
				ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
				_ = m.supa.DeleteSessionQR(ctx, kodeOutlet)
				cancel()
			case "timeout":
				ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
				_ = m.supa.DeleteSessionQR(ctx, kodeOutlet)
				_ = m.supa.UpsertSession(ctx, SessionPatch{
					KodeOutlet: kodeOutlet,
					Status:     "DISCONNECTED",
					LastError:  strPtr("QR Code kadaluarsa. Silakan klik Hubungkan WhatsApp lagi."),
				})
				cancel()
				sess.mu.Lock()
				if sess.client != nil && sess.client.Store.ID == nil {
					sess.client.Disconnect()
					sess.status = "DISCONNECTED"
				}
				sess.mu.Unlock()
			}
		}
	}()

	return map[string]any{
		"kode_outlet": kodeOutlet,
		"status":      "QR_REQUIRED",
		"message":     "QR pairing dimulai. Silakan scan QR pada layar WHM.",
	}, nil
}

func (m *SessionManager) DisconnectSession(kodeOutlet string, actor ActorInfo) (map[string]any, error) {
	sess := m.getOrCreateSession(kodeOutlet)
	sess.mu.Lock()
	defer sess.mu.Unlock()

	if sess.client != nil {
		if sess.client.Store.ID != nil && sess.client.IsConnected() {
			ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
			if err := sess.client.Logout(ctx); err != nil {
				log.Printf("[BRIDGE] logout %s warning: %v", kodeOutlet, err)
			}
			cancel()
		}
		sess.client.Disconnect()
		sess.client = nil
	}
	if sess.container != nil {
		_ = sess.container.Close()
		sess.container = nil
	}

	// Remove SQLite session file so next connect starts clean QR pairing
	dbPath := m.dbPathForOutlet(kodeOutlet)
	_ = os.Remove(dbPath)
	_ = os.Remove(dbPath + "-wal")
	_ = os.Remove(dbPath + "-shm")

	sess.status = "DISCONNECTED"
	sess.qrActive = false
	sess.waJID = ""
	sess.waPhone = ""
	sess.waPushName = ""
	sess.lastError = ""

	nowStr := time.Now().UTC().Format(time.RFC3339)
	ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
	defer cancel()

	_ = m.supa.DeleteSessionQR(ctx, kodeOutlet)
	_ = m.supa.UpsertSession(ctx, SessionPatch{
		KodeOutlet:         kodeOutlet,
		Status:             "DISCONNECTED",
		WaJID:              strPtr(""),
		WaPhone:            strPtr(""),
		WaPushName:         strPtr(""),
		LastDisconnectedAt: &nowStr,
		DisconnectedBy:     actor.UID,
		DisconnectedByName: actor.Name,
	})
	_ = m.supa.InsertAuditLog(ctx, kodeOutlet, "DISCONNECTED", actor.UID, actor.Name, actor.Role, map[string]any{
		"manual": true,
	})

	return map[string]any{
		"kode_outlet": kodeOutlet,
		"status":      "DISCONNECTED",
	}, nil
}

func (m *SessionManager) GetStatus(kodeOutlet string) map[string]any {
	sess := m.getOrCreateSession(kodeOutlet)
	sess.mu.Lock()
	defer sess.mu.Unlock()

	liveConnected := sess.client != nil && sess.client.IsConnected() && sess.client.IsLoggedIn()
	status := sess.status
	if liveConnected {
		status = "CONNECTED"
	}

	return map[string]any{
		"kode_outlet":    kodeOutlet,
		"status":         status,
		"live_connected": liveConnected,
		"wa_jid":         sess.waJID,
		"wa_phone":       sess.waPhone,
		"wa_push_name":   sess.waPushName,
		"last_error":     sess.lastError,
	}
}

func (s *OutletSession) allowSend(limitPerMin int) bool {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	now := time.Now()
	cutoff := now.Add(-1 * time.Minute)
	kept := s.sendWindow[:0]
	for _, t := range s.sendWindow {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= limitPerMin {
		s.sendWindow = kept
		return false
	}
	s.sendWindow = append(kept, now)
	return true
}

func (m *SessionManager) SendText(
	kodeOutlet, chatID, remoteJID, text string,
	actorUID, actorName string,
	actorRole int,
) (map[string]any, error) {
	sess := m.getOrCreateSession(kodeOutlet)
	sess.mu.Lock()
	client := sess.client
	connected := client != nil && client.IsConnected() && client.IsLoggedIn()
	sess.mu.Unlock()

	if !connected {
		return nil, fmt.Errorf("WhatsApp outlet %s belum terhubung", kodeOutlet)
	}
	if !sess.allowSend(m.cfg.MaxOutboundPerMinOutlet) {
		return nil, fmt.Errorf("batas pengiriman pesan outlet tercapai (maksimal %d pesan/menit)", m.cfg.MaxOutboundPerMinOutlet)
	}

	jid, err := ParseTargetJID(remoteJID)
	if err != nil {
		return nil, fmt.Errorf("tujuan JID tidak valid: %w", err)
	}

	msgID := client.GenerateMessageID()
	m.recordWhmMeta(msgID, actorUID, actorName, actorRole)

	ctx, cancel := context.WithTimeout(m.rootCtx, 15*time.Second)
	defer cancel()

	resp, err := client.SendMessage(ctx, jid, &waE2E.Message{
		Conversation: proto.String(text),
	}, whatsmeow.SendRequestExtra{ID: msgID})
	if err != nil {
		_ = m.supa.InsertAuditLog(ctx, kodeOutlet, "SEND_FAILED", &actorUID, &actorName, &actorRole, map[string]any{
			"chat_id": chatID,
			"error":   err.Error(),
		})
		return nil, fmt.Errorf("gagal mengirim pesan WhatsApp: %w", err)
	}

	msgTS := resp.Timestamp
	if msgTS.IsZero() {
		msgTS = time.Now().UTC()
	}

	canonicalJID, lidStr, phone := m.resolveJIDDetails(ctx, client, jid, waTypes.EmptyJID)
	preview := TruncatePreview(text, 140)
	chatRow, err := m.supa.UpsertChat(ctx, kodeOutlet, canonicalJID, lidStr, phone, "", preview, "text", true, msgTS, false)
	if err == nil && chatRow != nil {
		_ = m.supa.UpsertMessage(ctx, MessageUpsert{
			ChatID:           chatRow.ID,
			KodeOutlet:       kodeOutlet,
			WaMessageID:      resp.ID,
			Direction:        "OUTBOUND",
			FromMe:           true,
			MessageType:      "text",
			Body:             strPtr(text),
			Status:           "SENT",
			SentBySource:     "WHM",
			SentByUserID:     strPtr(actorUID),
			SentByName:       strPtr(actorName),
			SentByRole:       &actorRole,
			MessageTimestamp: msgTS.UTC().Format(time.RFC3339),
		})
	}

	return map[string]any{
		"ok":            true,
		"wa_message_id": resp.ID,
		"timestamp":     msgTS.UTC().Format(time.RFC3339),
	}, nil
}

func (m *SessionManager) SendMedia(
	kodeOutlet, chatID, remoteJID, mediaPath, mediaMime, mediaFilename, caption string,
	actorUID, actorName string,
	actorRole int,
) (map[string]any, error) {
	sess := m.getOrCreateSession(kodeOutlet)
	sess.mu.Lock()
	client := sess.client
	connected := client != nil && client.IsConnected() && client.IsLoggedIn()
	sess.mu.Unlock()

	if !connected {
		return nil, fmt.Errorf("WhatsApp outlet %s belum terhubung", kodeOutlet)
	}
	if !sess.allowSend(m.cfg.MaxOutboundPerMinOutlet) {
		return nil, fmt.Errorf("batas pengiriman pesan outlet tercapai (maksimal %d pesan/menit)", m.cfg.MaxOutboundPerMinOutlet)
	}

	jid, err := ParseTargetJID(remoteJID)
	if err != nil {
		return nil, fmt.Errorf("tujuan JID tidak valid: %w", err)
	}

	ctx, cancel := context.WithTimeout(m.rootCtx, 30*time.Second)
	defer cancel()

	rawBytes, err := m.supa.DownloadMediaFromStorage(ctx, mediaPath, m.cfg.MaxMediaBytes)
	if err != nil {
		return nil, err
	}

	isImage := strings.HasPrefix(strings.ToLower(mediaMime), "image/")
	waMediaType := whatsmeow.MediaDocument
	msgType := "document"
	if isImage {
		waMediaType = whatsmeow.MediaImage
		msgType = "image"
	}

	uploaded, err := client.Upload(ctx, rawBytes, waMediaType)
	if err != nil {
		return nil, fmt.Errorf("gagal mengunggah media ke server WhatsApp: %w", err)
	}

	var waMsg *waE2E.Message
	if isImage {
		imgMsg := &waE2E.ImageMessage{
			URL:           proto.String(uploaded.URL),
			DirectPath:    proto.String(uploaded.DirectPath),
			MediaKey:      uploaded.MediaKey,
			Mimetype:      proto.String(mediaMime),
			FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256:    uploaded.FileSHA256,
			FileLength:    proto.Uint64(uint64(len(rawBytes))),
		}
		if caption != "" {
			imgMsg.Caption = proto.String(caption)
		}
		waMsg = &waE2E.Message{ImageMessage: imgMsg}
	} else {
		docMsg := &waE2E.DocumentMessage{
			URL:           proto.String(uploaded.URL),
			DirectPath:    proto.String(uploaded.DirectPath),
			MediaKey:      uploaded.MediaKey,
			Mimetype:      proto.String(mediaMime),
			FileName:      proto.String(SanitizeFilename(mediaFilename)),
			Title:         proto.String(SanitizeFilename(mediaFilename)),
			FileEncSHA256: uploaded.FileEncSHA256,
			FileSHA256:    uploaded.FileSHA256,
			FileLength:    proto.Uint64(uint64(len(rawBytes))),
		}
		if caption != "" {
			docMsg.Caption = proto.String(caption)
		}
		waMsg = &waE2E.Message{DocumentMessage: docMsg}
	}

	msgID := client.GenerateMessageID()
	m.recordWhmMeta(msgID, actorUID, actorName, actorRole)

	resp, err := client.SendMessage(ctx, jid, waMsg, whatsmeow.SendRequestExtra{ID: msgID})
	if err != nil {
		return nil, fmt.Errorf("gagal mengirim media WhatsApp: %w", err)
	}

	msgTS := resp.Timestamp
	if msgTS.IsZero() {
		msgTS = time.Now().UTC()
	}

	preview := caption
	if preview == "" {
		if isImage {
			preview = "[Gambar]"
		} else {
			preview = "[Dokumen] " + SanitizeFilename(mediaFilename)
		}
	}

	canonicalJID, lidStr, phone := m.resolveJIDDetails(ctx, client, jid, waTypes.EmptyJID)
	chatRow, err := m.supa.UpsertChat(ctx, kodeOutlet, canonicalJID, lidStr, phone, "", TruncatePreview(preview, 140), msgType, true, msgTS, false)
	if err == nil && chatRow != nil {
		sizeVal := int64(len(rawBytes))
		var bodyPtr *string
		if caption != "" {
			bodyPtr = strPtr(caption)
		}
		_ = m.supa.UpsertMessage(ctx, MessageUpsert{
			ChatID:           chatRow.ID,
			KodeOutlet:       kodeOutlet,
			WaMessageID:      resp.ID,
			Direction:        "OUTBOUND",
			FromMe:           true,
			MessageType:      msgType,
			Body:             bodyPtr,
			MediaPath:        strPtr(mediaPath),
			MediaMime:        strPtr(mediaMime),
			MediaFilename:    strPtr(SanitizeFilename(mediaFilename)),
			MediaSize:        &sizeVal,
			Status:           "SENT",
			SentBySource:     "WHM",
			SentByUserID:     strPtr(actorUID),
			SentByName:       strPtr(actorName),
			SentByRole:       &actorRole,
			MessageTimestamp: msgTS.UTC().Format(time.RFC3339),
		})
	}

	return map[string]any{
		"ok":            true,
		"wa_message_id": resp.ID,
		"timestamp":     msgTS.UTC().Format(time.RFC3339),
	}, nil
}

func (m *SessionManager) recordWhmMeta(msgID, uid, name string, role int) {
	m.metaMu.Lock()
	defer m.metaMu.Unlock()
	m.whmSentMeta[msgID] = sentMetaEntry{
		UserID:    uid,
		UserName:  name,
		UserRole:  role,
		CreatedAt: time.Now(),
	}
}

func (m *SessionManager) takeWhmMeta(msgID string) (sentMetaEntry, bool) {
	m.metaMu.Lock()
	defer m.metaMu.Unlock()
	entry, ok := m.whmSentMeta[msgID]
	if ok {
		delete(m.whmSentMeta, msgID)
	}
	return entry, ok
}

func (m *SessionManager) resolveJIDDetails(ctx context.Context, client *whatsmeow.Client, chatJID, altJID waTypes.JID) (canonicalJID, lidStr, phone string) {
	chatNonAD := chatJID.ToNonAD()
	altNonAD := altJID.ToNonAD()

	if chatNonAD.Server == waTypes.HiddenUserServer {
		lidStr = chatNonAD.String()
		if altNonAD.Server == waTypes.DefaultUserServer {
			phone = PhoneFromJID(altNonAD)
			canonicalJID = altNonAD.String()
			return
		}
		if client != nil && client.Store != nil && client.Store.LIDs != nil {
			if pnJID, err := client.Store.LIDs.GetPNForLID(ctx, chatNonAD); err == nil && !pnJID.IsEmpty() {
				pnNonAD := pnJID.ToNonAD()
				phone = PhoneFromJID(pnNonAD)
				canonicalJID = pnNonAD.String()
				return
			}
		}
		canonicalJID = lidStr
		return
	}

	if chatNonAD.Server == waTypes.DefaultUserServer {
		canonicalJID = chatNonAD.String()
		phone = PhoneFromJID(chatNonAD)
		if altNonAD.Server == waTypes.HiddenUserServer {
			lidStr = altNonAD.String()
		}
		return
	}

	canonicalJID = chatNonAD.String()
	return
}

func (m *SessionManager) handleWAEvent(sess *OutletSession, evt any) {
	switch v := evt.(type) {
	case *events.Connected:
		ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
		defer cancel()

		sess.mu.Lock()
		var jidStr, phone, push string
		var actor *ActorInfo
		if sess.client != nil && sess.client.Store != nil && sess.client.Store.ID != nil {
			jidStr = sess.client.Store.ID.ToNonAD().String()
			phone = PhoneFromJID(sess.client.Store.ID.ToNonAD())
			push = sess.client.Store.PushName
		}
		sess.status = "CONNECTED"
		sess.waJID = jidStr
		sess.waPhone = phone
		sess.waPushName = push
		sess.lastError = ""
		actor = sess.actorOnPair
		sess.actorOnPair = nil
		sess.mu.Unlock()

		nowStr := time.Now().UTC().Format(time.RFC3339)
		patch := SessionPatch{
			KodeOutlet:      sess.kodeOutlet,
			Status:          "CONNECTED",
			WaJID:           &jidStr,
			WaPhone:         &phone,
			WaPushName:      &push,
			LastConnectedAt: &nowStr,
			LastHeartbeatAt: &nowStr,
			LastError:       strPtr(""),
		}
		if actor != nil {
			patch.ConnectedBy = actor.UID
			patch.ConnectedByName = actor.Name
			_ = m.supa.InsertAuditLog(ctx, sess.kodeOutlet, "CONNECTED", actor.UID, actor.Name, actor.Role, map[string]any{
				"wa_phone": phone,
			})
		}
		_ = m.supa.DeleteSessionQR(ctx, sess.kodeOutlet)
		_ = m.supa.UpsertSession(ctx, patch)
		log.Printf("[BRIDGE] outlet %s CONNECTED (%s)", sess.kodeOutlet, phone)

	case *events.Disconnected:
		ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
		defer cancel()
		nowStr := time.Now().UTC().Format(time.RFC3339)

		sess.mu.Lock()
		if sess.status != "DISCONNECTED" {
			sess.status = "RECONNECTING"
		}
		curStatus := sess.status
		sess.mu.Unlock()

		_ = m.supa.UpsertSession(ctx, SessionPatch{
			KodeOutlet:         sess.kodeOutlet,
			Status:             curStatus,
			LastDisconnectedAt: &nowStr,
		})

	case *events.LoggedOut:
		ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
		defer cancel()
		nowStr := time.Now().UTC().Format(time.RFC3339)

		sess.mu.Lock()
		sess.status = "DISCONNECTED"
		sess.waJID = ""
		sess.waPhone = ""
		sess.waPushName = ""
		sess.lastError = "Perangkat keluar dari WhatsApp (Logged Out)."
		if sess.client != nil {
			sess.client.Disconnect()
			sess.client = nil
		}
		if sess.container != nil {
			_ = sess.container.Close()
			sess.container = nil
		}
		dbPath := m.dbPathForOutlet(sess.kodeOutlet)
		_ = os.Remove(dbPath)
		_ = os.Remove(dbPath + "-wal")
		_ = os.Remove(dbPath + "-shm")
		sess.mu.Unlock()

		_ = m.supa.DeleteSessionQR(ctx, sess.kodeOutlet)
		_ = m.supa.UpsertSession(ctx, SessionPatch{
			KodeOutlet:         sess.kodeOutlet,
			Status:             "DISCONNECTED",
			WaJID:              strPtr(""),
			WaPhone:            strPtr(""),
			WaPushName:         strPtr(""),
			LastDisconnectedAt: &nowStr,
			LastError:          strPtr("Perangkat keluar dari WhatsApp (Logged Out)."),
		})
		_ = m.supa.InsertAuditLog(ctx, sess.kodeOutlet, "LOGGED_OUT", nil, nil, nil, map[string]any{
			"reason": v.Reason.String(),
		})

	case *events.Receipt:
		ctx, cancel := context.WithTimeout(m.rootCtx, 10*time.Second)
		defer cancel()
		var nextStatus string
		switch v.Type {
		case waTypes.ReceiptTypeDelivered:
			nextStatus = "DELIVERED"
		case waTypes.ReceiptTypeRead, waTypes.ReceiptTypeReadSelf:
			nextStatus = "READ"
		}
		if nextStatus != "" {
			for _, msgID := range v.MessageIDs {
				_ = m.supa.UpdateMessageStatus(ctx, sess.kodeOutlet, msgID, nextStatus)
			}
		}

	case *events.Message:
		m.handleIncomingOrSyncMessage(sess, v)
	}
}

func (m *SessionManager) handleIncomingOrSyncMessage(sess *OutletSession, evt *events.Message) {
	// Strict 1-on-1 only: ignore groups, status@broadcast, newsletters, broadcast lists
	if evt.Info.IsGroup {
		return
	}
	chatServer := evt.Info.Chat.Server
	if chatServer != waTypes.DefaultUserServer && chatServer != waTypes.HiddenUserServer {
		return
	}
	if evt.Info.Chat.User == "status" || evt.Info.IsIncomingBroadcast() {
		return
	}
	if evt.Message == nil {
		return
	}

	// Skip protocol-only sync/reaction/empty messages in Phase 1
	if evt.Message.GetProtocolMessage() != nil &&
		evt.Message.GetConversation() == "" &&
		evt.Message.GetExtendedTextMessage() == nil &&
		evt.Message.GetImageMessage() == nil &&
		evt.Message.GetDocumentMessage() == nil {
		return
	}

	sess.mu.Lock()
	client := sess.client
	sess.mu.Unlock()

	ctx, cancel := context.WithTimeout(m.rootCtx, 30*time.Second)
	defer cancel()

	altJID := evt.Info.SenderAlt
	if evt.Info.IsFromMe && !evt.Info.RecipientAlt.IsEmpty() {
		altJID = evt.Info.RecipientAlt
	}

	canonicalJID, lidStr, phone := m.resolveJIDDetails(ctx, client, evt.Info.Chat, altJID)
	contactName := ""
	if !evt.Info.IsFromMe {
		contactName = strings.TrimSpace(evt.Info.PushName)
	}

	msgType, bodyText, mediaPath, mediaMime, mediaFilename, mediaSize, preview := m.extractAndStorePayload(
		ctx, client, sess.kodeOutlet, evt,
	)
	if msgType == "" {
		return
	}

	quotedID, quotedPreview := extractQuotedInfo(evt.Message)

	msgTS := evt.Info.Timestamp
	if msgTS.IsZero() {
		msgTS = time.Now().UTC()
	}

	direction := "INBOUND"
	status := "RECEIVED"
	sentBySource := "CUSTOMER"
	var sentByUserID *string
	var sentByName *string
	var sentByRole *int

	if evt.Info.IsFromMe {
		direction = "OUTBOUND"
		status = "SENT"
		if meta, ok := m.takeWhmMeta(evt.Info.ID); ok {
			sentBySource = "WHM"
			sentByUserID = strPtr(meta.UserID)
			sentByName = strPtr(meta.UserName)
			sentByRole = &meta.UserRole
		} else {
			sentBySource = "PHONE"
			sentByName = strPtr("HP Outlet")
		}
	}

	chatRow, err := m.supa.UpsertChat(
		ctx,
		sess.kodeOutlet,
		canonicalJID,
		lidStr,
		phone,
		contactName,
		TruncatePreview(preview, 140),
		msgType,
		evt.Info.IsFromMe,
		msgTS,
		!evt.Info.IsFromMe,
	)
	if err != nil || chatRow == nil {
		log.Printf("[BRIDGE] upsert chat %s error: %v", sess.kodeOutlet, err)
		return
	}

	err = m.supa.UpsertMessage(ctx, MessageUpsert{
		ChatID:            chatRow.ID,
		KodeOutlet:        sess.kodeOutlet,
		WaMessageID:       evt.Info.ID,
		Direction:         direction,
		FromMe:            evt.Info.IsFromMe,
		MessageType:       msgType,
		Body:              bodyText,
		MediaPath:         mediaPath,
		MediaMime:         mediaMime,
		MediaFilename:     mediaFilename,
		MediaSize:         mediaSize,
		QuotedWaMessageID: quotedID,
		QuotedPreview:     quotedPreview,
		Status:            status,
		SentBySource:      sentBySource,
		SentByUserID:      sentByUserID,
		SentByName:        sentByName,
		SentByRole:        sentByRole,
		MessageTimestamp:  msgTS.UTC().Format(time.RFC3339),
	})
	if err != nil {
		log.Printf("[BRIDGE] upsert message %s/%s error: %v", sess.kodeOutlet, evt.Info.ID, err)
	}
}

func (m *SessionManager) extractAndStorePayload(
	ctx context.Context,
	client *whatsmeow.Client,
	kodeOutlet string,
	evt *events.Message,
) (msgType string, bodyText, mediaPath, mediaMime, mediaFilename *string, mediaSize *int64, preview string) {
	msg := unwrapEphemeral(evt.Message)
	if msg == nil {
		return "", nil, nil, nil, nil, nil, ""
	}

	if txt := msg.GetConversation(); txt != "" {
		return "text", strPtr(txt), nil, nil, nil, nil, txt
	}
	if ext := msg.GetExtendedTextMessage(); ext != nil && ext.GetText() != "" {
		txt := ext.GetText()
		return "text", strPtr(txt), nil, nil, nil, nil, txt
	}

	if img := msg.GetImageMessage(); img != nil {
		capText := strings.TrimSpace(img.GetCaption())
		var bodyPtr *string
		if capText != "" {
			bodyPtr = strPtr(capText)
		}
		mimeType := img.GetMimetype()
		if mimeType == "" {
			mimeType = "image/jpeg"
		}
		preview = capText
		if preview == "" {
			preview = "[Gambar]"
		}

		if client != nil && int64(img.GetFileLength()) <= m.cfg.MaxMediaBytes {
			if raw, err := client.Download(ctx, img); err == nil && int64(len(raw)) <= m.cfg.MaxMediaBytes {
				ext := ".jpg"
				if exts, _ := mime.ExtensionsByType(mimeType); len(exts) > 0 {
					ext = exts[0]
				}
				fname := SanitizeFilename(evt.Info.ID + ext)
				objPath := fmt.Sprintf("%s/inbound/%s/%s", kodeOutlet, time.Now().Format("2006-01"), fname)
				if upErr := m.supa.UploadMediaToStorage(ctx, objPath, mimeType, raw); upErr == nil {
					sz := int64(len(raw))
					return "image", bodyPtr, strPtr(objPath), strPtr(mimeType), strPtr(fname), &sz, preview
				}
			}
		}
		return "image", bodyPtr, nil, strPtr(mimeType), nil, nil, preview
	}

	if doc := msg.GetDocumentMessage(); doc != nil {
		capText := strings.TrimSpace(doc.GetCaption())
		fname := SanitizeFilename(doc.GetFileName())
		if fname == "lampiran" && doc.GetTitle() != "" {
			fname = SanitizeFilename(doc.GetTitle())
		}
		mimeType := doc.GetMimetype()
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		var bodyPtr *string
		if capText != "" {
			bodyPtr = strPtr(capText)
		}
		preview = "[Dokumen] " + fname
		if capText != "" {
			preview = capText
		}

		if client != nil && int64(doc.GetFileLength()) <= m.cfg.MaxMediaBytes {
			if raw, err := client.Download(ctx, doc); err == nil && int64(len(raw)) <= m.cfg.MaxMediaBytes {
				objPath := fmt.Sprintf("%s/inbound/%s/%s_%s", kodeOutlet, time.Now().Format("2006-01"), evt.Info.ID, fname)
				if upErr := m.supa.UploadMediaToStorage(ctx, objPath, mimeType, raw); upErr == nil {
					sz := int64(len(raw))
					return "document", bodyPtr, strPtr(objPath), strPtr(mimeType), strPtr(fname), &sz, preview
				}
			}
		}
		return "document", bodyPtr, nil, strPtr(mimeType), strPtr(fname), nil, preview
	}

	if msg.GetAudioMessage() != nil {
		return "audio", strPtr("[Pesan Suara]"), nil, nil, nil, nil, "[Pesan Suara]"
	}
	if vid := msg.GetVideoMessage(); vid != nil {
		label := "[Video]"
		if c := strings.TrimSpace(vid.GetCaption()); c != "" {
			label = "[Video] " + c
		}
		return "video", strPtr(label), nil, nil, nil, nil, label
	}
	if msg.GetStickerMessage() != nil {
		return "sticker", strPtr("[Stiker]"), nil, nil, nil, nil, "[Stiker]"
	}
	if loc := msg.GetLocationMessage(); loc != nil {
		label := fmt.Sprintf("[Lokasi] %.6f, %.6f", loc.GetDegreesLatitude(), loc.GetDegreesLongitude())
		return "location", strPtr(label), nil, nil, nil, nil, label
	}

	return "", nil, nil, nil, nil, nil, ""
}

func unwrapEphemeral(msg *waE2E.Message) *waE2E.Message {
	if msg == nil {
		return nil
	}
	if msg.GetEphemeralMessage() != nil && msg.GetEphemeralMessage().GetMessage() != nil {
		return unwrapEphemeral(msg.GetEphemeralMessage().GetMessage())
	}
	if msg.GetViewOnceMessage() != nil && msg.GetViewOnceMessage().GetMessage() != nil {
		return unwrapEphemeral(msg.GetViewOnceMessage().GetMessage())
	}
	if msg.GetViewOnceMessageV2() != nil && msg.GetViewOnceMessageV2().GetMessage() != nil {
		return unwrapEphemeral(msg.GetViewOnceMessageV2().GetMessage())
	}
	return msg
}

func extractQuotedInfo(msg *waE2E.Message) (quotedID, quotedPreview *string) {
	unwrapped := unwrapEphemeral(msg)
	if unwrapped == nil {
		return nil, nil
	}
	var ctxInfo *waE2E.ContextInfo
	switch {
	case unwrapped.GetExtendedTextMessage() != nil:
		ctxInfo = unwrapped.GetExtendedTextMessage().GetContextInfo()
	case unwrapped.GetImageMessage() != nil:
		ctxInfo = unwrapped.GetImageMessage().GetContextInfo()
	case unwrapped.GetDocumentMessage() != nil:
		ctxInfo = unwrapped.GetDocumentMessage().GetContextInfo()
	}
	if ctxInfo == nil || ctxInfo.GetStanzaID() == "" {
		return nil, nil
	}
	qID := ctxInfo.GetStanzaID()
	quotedID = &qID
	if qm := ctxInfo.GetQuotedMessage(); qm != nil {
		prev := extractShortQuotedText(qm)
		if prev != "" {
			p := TruncatePreview(prev, 100)
			quotedPreview = &p
		}
	}
	return quotedID, quotedPreview
}

func extractShortQuotedText(qm *waE2E.Message) string {
	if qm == nil {
		return ""
	}
	if qm.GetConversation() != "" {
		return qm.GetConversation()
	}
	if qm.GetExtendedTextMessage() != nil {
		return qm.GetExtendedTextMessage().GetText()
	}
	if qm.GetImageMessage() != nil {
		if c := qm.GetImageMessage().GetCaption(); c != "" {
			return "[Gambar] " + c
		}
		return "[Gambar]"
	}
	if qm.GetDocumentMessage() != nil {
		return "[Dokumen] " + qm.GetDocumentMessage().GetFileName()
	}
	return ""
}

func strPtr(s string) *string {
	return &s
}
