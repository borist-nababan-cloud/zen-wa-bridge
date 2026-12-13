package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type SupabaseClient struct {
	baseURL        string
	serviceRoleKey string
	bucket         string
	restHTTP       *http.Client
	storageHTTP    *http.Client
}

func NewSupabaseClient(cfg *Config) *SupabaseClient {
	return &SupabaseClient{
		baseURL:        cfg.SupabaseURL,
		serviceRoleKey: cfg.SupabaseServiceRoleKey,
		bucket:         cfg.StorageBucket,
		restHTTP:       &http.Client{Timeout: 15 * time.Second},
		storageHTTP:    &http.Client{Timeout: 30 * time.Second},
	}
}

type SessionPatch struct {
	KodeOutlet         string  `json:"kode_outlet"`
	Status             string  `json:"status"`
	WaJID              *string `json:"wa_jid,omitempty"`
	WaPhone            *string `json:"wa_phone,omitempty"`
	WaPushName         *string `json:"wa_push_name,omitempty"`
	LastConnectedAt    *string `json:"last_connected_at,omitempty"`
	LastDisconnectedAt *string `json:"last_disconnected_at,omitempty"`
	LastHeartbeatAt    *string `json:"last_heartbeat_at,omitempty"`
	LastError          *string `json:"last_error,omitempty"`
	ConnectedBy        *string `json:"connected_by,omitempty"`
	ConnectedByName    *string `json:"connected_by_name,omitempty"`
	DisconnectedBy     *string `json:"disconnected_by,omitempty"`
	DisconnectedByName *string `json:"disconnected_by_name,omitempty"`
}

type ChatRecord struct {
	ID                 string  `json:"id"`
	KodeOutlet         string  `json:"kode_outlet"`
	RemoteJID          string  `json:"remote_jid"`
	RemoteLID          *string `json:"remote_lid"`
	PhoneNumber        *string `json:"phone_number"`
	ContactName        *string `json:"contact_name"`
	UnreadCount        int     `json:"unread_count"`
	LastMessagePreview *string `json:"last_message_preview"`
	LastMessageType    string  `json:"last_message_type"`
	LastMessageFromMe  bool    `json:"last_message_from_me"`
	LastMessageAt      string  `json:"last_message_at"`
}

type MessageUpsert struct {
	ChatID            string  `json:"chat_id"`
	KodeOutlet        string  `json:"kode_outlet"`
	WaMessageID       string  `json:"wa_message_id"`
	Direction         string  `json:"direction"`
	FromMe            bool    `json:"from_me"`
	MessageType       string  `json:"message_type"`
	Body              *string `json:"body"`
	MediaPath         *string `json:"media_path"`
	MediaMime         *string `json:"media_mime"`
	MediaFilename     *string `json:"media_filename"`
	MediaSize         *int64  `json:"media_size"`
	QuotedWaMessageID *string `json:"quoted_wa_message_id"`
	QuotedPreview     *string `json:"quoted_preview"`
	Status            string  `json:"status"`
	SentBySource      string  `json:"sent_by_source"`
	SentByUserID      *string `json:"sent_by_user_id"`
	SentByName        *string `json:"sent_by_name"`
	SentByRole        *int    `json:"sent_by_role"`
	MessageTimestamp  string  `json:"message_timestamp"`
}

func (s *SupabaseClient) applyAuthHeaders(req *http.Request) {
	req.Header.Set("apikey", s.serviceRoleKey)
	req.Header.Set("User-Agent", "zen-wa-bridge/1.0")
	// Modern Supabase Secret keys (sb_secret_...) are NOT JWTs and must ONLY be sent
	// via the `apikey` header; legacy service_role JWTs (eyJ...) also use Bearer.
	if !strings.HasPrefix(s.serviceRoleKey, "sb_secret_") {
		req.Header.Set("Authorization", "Bearer "+s.serviceRoleKey)
	}
}

func (s *SupabaseClient) doREST(ctx context.Context, method, path string, payload any, prefer string) ([]byte, int, error) {
	var bodyReader io.Reader
	if payload != nil {
		b, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, err
		}
		bodyReader = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, bodyReader)
	if err != nil {
		return nil, 0, err
	}
	s.applyAuthHeaders(req)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if prefer != "" {
		req.Header.Set("Prefer", prefer)
	}

	resp, err := s.restHTTP.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return respBytes, resp.StatusCode, fmt.Errorf("supabase %s %s failed (%d): %s", method, path, resp.StatusCode, string(respBytes))
	}
	return respBytes, resp.StatusCode, nil
}

func (s *SupabaseClient) UpsertSession(ctx context.Context, patch SessionPatch) error {
	_, _, err := s.doREST(
		ctx,
		http.MethodPost,
		"/rest/v1/crm_wa_sessions?on_conflict=kode_outlet",
		patch,
		"resolution=merge-duplicates,return=minimal",
	)
	return err
}

func (s *SupabaseClient) UpdateSessionHeartbeat(ctx context.Context, kodeOutlet string) error {
	nowStr := time.Now().UTC().Format(time.RFC3339)
	payload := map[string]any{
		"last_heartbeat_at": nowStr,
	}
	_, _, err := s.doREST(
		ctx,
		http.MethodPatch,
		"/rest/v1/crm_wa_sessions?kode_outlet=eq."+url.QueryEscape(kodeOutlet),
		payload,
		"return=minimal",
	)
	return err
}

func (s *SupabaseClient) UpsertSessionQR(ctx context.Context, kodeOutlet, qrCode string, expiresAt time.Time) error {
	payload := map[string]any{
		"kode_outlet": kodeOutlet,
		"qr_code":     qrCode,
		"expires_at":  expiresAt.UTC().Format(time.RFC3339),
	}
	_, _, err := s.doREST(
		ctx,
		http.MethodPost,
		"/rest/v1/crm_wa_session_qr?on_conflict=kode_outlet",
		payload,
		"resolution=merge-duplicates,return=minimal",
	)
	return err
}

func (s *SupabaseClient) DeleteSessionQR(ctx context.Context, kodeOutlet string) error {
	_, _, err := s.doREST(
		ctx,
		http.MethodDelete,
		"/rest/v1/crm_wa_session_qr?kode_outlet=eq."+url.QueryEscape(kodeOutlet),
		nil,
		"return=minimal",
	)
	return err
}

func (s *SupabaseClient) InsertAuditLog(ctx context.Context, kodeOutlet, action string, actorUID, actorName *string, actorRole *int, details map[string]any) error {
	if details == nil {
		details = map[string]any{}
	}
	payload := map[string]any{
		"kode_outlet": kodeOutlet,
		"action":      action,
		"actor_uid":   actorUID,
		"actor_name":  actorName,
		"actor_role":  actorRole,
		"details":     details,
	}
	_, _, err := s.doREST(ctx, http.MethodPost, "/rest/v1/crm_wa_audit_logs", payload, "return=minimal")
	return err
}

func (s *SupabaseClient) FindChatByOutletAndKeys(ctx context.Context, kodeOutlet, remoteJID, remoteLID, phoneNumber string) (*ChatRecord, error) {
	// 1. Exact remote_jid match
	if remoteJID != "" {
		path := fmt.Sprintf("/rest/v1/crm_wa_chats?kode_outlet=eq.%s&remote_jid=eq.%s&limit=1",
			url.QueryEscape(kodeOutlet), url.QueryEscape(remoteJID))
		if raw, _, err := s.doREST(ctx, http.MethodGet, path, nil, ""); err == nil {
			var rows []ChatRecord
			if json.Unmarshal(raw, &rows) == nil && len(rows) > 0 {
				return &rows[0], nil
			}
		}
	}

	// 2. Match by remote_lid (if WhatsApp switched between PN and LID)
	if remoteLID != "" {
		path := fmt.Sprintf("/rest/v1/crm_wa_chats?kode_outlet=eq.%s&remote_lid=eq.%s&limit=1",
			url.QueryEscape(kodeOutlet), url.QueryEscape(remoteLID))
		if raw, _, err := s.doREST(ctx, http.MethodGet, path, nil, ""); err == nil {
			var rows []ChatRecord
			if json.Unmarshal(raw, &rows) == nil && len(rows) > 0 {
				return &rows[0], nil
			}
		}
	}

	// 3. Match by normalized phone_number
	if phoneNumber != "" {
		path := fmt.Sprintf("/rest/v1/crm_wa_chats?kode_outlet=eq.%s&phone_number=eq.%s&limit=1",
			url.QueryEscape(kodeOutlet), url.QueryEscape(phoneNumber))
		if raw, _, err := s.doREST(ctx, http.MethodGet, path, nil, ""); err == nil {
			var rows []ChatRecord
			if json.Unmarshal(raw, &rows) == nil && len(rows) > 0 {
				return &rows[0], nil
			}
		}
	}

	return nil, nil
}

func (s *SupabaseClient) UpsertChat(
	ctx context.Context,
	kodeOutlet, remoteJID, remoteLID, phoneNumber, contactName, preview, msgType string,
	fromMe bool,
	msgTimestamp time.Time,
	incrementUnread bool,
) (*ChatRecord, error) {
	existing, err := s.FindChatByOutletAndKeys(ctx, kodeOutlet, remoteJID, remoteLID, phoneNumber)
	if err != nil {
		return nil, err
	}

	tsStr := msgTimestamp.UTC().Format(time.RFC3339)

	if existing != nil {
		patch := map[string]any{
			"last_message_preview": preview,
			"last_message_type":    msgType,
			"last_message_from_me": fromMe,
			"last_message_at":      tsStr,
		}
		// Upgrade LID chat JID to PN JID when phone becomes known
		if remoteJID != "" && strings.HasSuffix(existing.RemoteJID, "@lid") && strings.HasSuffix(remoteJID, "@s.whatsapp.net") {
			patch["remote_jid"] = remoteJID
		}
		if remoteLID != "" && (existing.RemoteLID == nil || *existing.RemoteLID == "") {
			patch["remote_lid"] = remoteLID
		}
		if phoneNumber != "" && (existing.PhoneNumber == nil || *existing.PhoneNumber == "") {
			patch["phone_number"] = phoneNumber
		}
		if contactName != "" && !fromMe {
			patch["contact_name"] = contactName
		}
		if incrementUnread && !fromMe {
			patch["unread_count"] = existing.UnreadCount + 1
		} else if fromMe {
			patch["unread_count"] = 0
		}

		raw, _, err := s.doREST(
			ctx,
			http.MethodPatch,
			"/rest/v1/crm_wa_chats?id=eq."+url.QueryEscape(existing.ID),
			patch,
			"return=representation",
		)
		if err != nil {
			return nil, err
		}
		var updated []ChatRecord
		if err := json.Unmarshal(raw, &updated); err == nil && len(updated) > 0 {
			return &updated[0], nil
		}
		return existing, nil
	}

	unread := 0
	if incrementUnread && !fromMe {
		unread = 1
	}

	payload := map[string]any{
		"kode_outlet":          kodeOutlet,
		"remote_jid":           remoteJID,
		"last_message_preview": preview,
		"last_message_type":    msgType,
		"last_message_from_me": fromMe,
		"last_message_at":      tsStr,
		"unread_count":         unread,
	}
	if remoteLID != "" {
		payload["remote_lid"] = remoteLID
	}
	if phoneNumber != "" {
		payload["phone_number"] = phoneNumber
	}
	if contactName != "" {
		payload["contact_name"] = contactName
	}

	raw, _, err := s.doREST(
		ctx,
		http.MethodPost,
		"/rest/v1/crm_wa_chats?on_conflict=kode_outlet,remote_jid",
		payload,
		"resolution=merge-duplicates,return=representation",
	)
	if err != nil {
		return nil, err
	}
	var inserted []ChatRecord
	if err := json.Unmarshal(raw, &inserted); err != nil || len(inserted) == 0 {
		return nil, fmt.Errorf("failed to parse inserted chat record: %v", err)
	}
	return &inserted[0], nil
}

func (s *SupabaseClient) UpsertMessage(ctx context.Context, msg MessageUpsert) error {
	_, _, err := s.doREST(
		ctx,
		http.MethodPost,
		"/rest/v1/crm_wa_messages?on_conflict=kode_outlet,wa_message_id",
		msg,
		"resolution=merge-duplicates,return=minimal",
	)
	return err
}

func (s *SupabaseClient) UpdateMessageStatus(ctx context.Context, kodeOutlet, waMessageID, status string) error {
	if waMessageID == "" {
		return nil
	}
	path := fmt.Sprintf("/rest/v1/crm_wa_messages?kode_outlet=eq.%s&wa_message_id=eq.%s",
		url.QueryEscape(kodeOutlet), url.QueryEscape(waMessageID))
	_, _, err := s.doREST(ctx, http.MethodPatch, path, map[string]any{"status": status}, "return=minimal")
	return err
}

func (s *SupabaseClient) UploadMediaToStorage(ctx context.Context, objectPath, mimeType string, data []byte) error {
	cleanPath := strings.TrimLeft(objectPath, "/")
	endpoint := fmt.Sprintf("%s/storage/v1/object/%s/%s", s.baseURL, s.bucket, cleanPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	s.applyAuthHeaders(req)
	req.Header.Set("Content-Type", mimeType)
	req.Header.Set("x-upsert", "true")

	resp, err := s.storageHTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("storage upload failed (%d): %s", resp.StatusCode, string(b))
	}
	return nil
}

func (s *SupabaseClient) DownloadMediaFromStorage(ctx context.Context, objectPath string, maxBytes int64) ([]byte, error) {
	cleanPath := strings.TrimLeft(objectPath, "/")
	endpoint := fmt.Sprintf("%s/storage/v1/object/%s/%s", s.baseURL, s.bucket, cleanPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	s.applyAuthHeaders(req)

	resp, err := s.storageHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("storage download failed (%d): %s", resp.StatusCode, string(b))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("ukuran media melebihi batas maksimal %d byte", maxBytes)
	}
	return data, nil
}
