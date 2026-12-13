package main

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
)

type Server struct {
	cfg     *Config
	manager *SessionManager
}

func NewServer(cfg *Config, manager *SessionManager) *Server {
	return &Server{
		cfg:     cfg,
		manager: manager,
	}
}

func (s *Server) Router() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealth)
	mux.HandleFunc("/api/sessions/connect", s.requireSecret(s.handleConnect))
	mux.HandleFunc("/api/sessions/disconnect", s.requireSecret(s.handleDisconnect))
	mux.HandleFunc("/api/sessions/status", s.requireSecret(s.handleStatus))
	mux.HandleFunc("/api/messages/send-text", s.requireSecret(s.handleSendText))
	mux.HandleFunc("/api/messages/send-media", s.requireSecret(s.handleSendMedia))
	return mux
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) requireSecret(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-Bridge-Secret")
		if len(got) == 0 || subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.BridgeSecret)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Unauthorized bridge request"})
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "ok",
		"active_sessions": s.manager.ActiveCount(),
	})
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	var req struct {
		KodeOutlet string  `json:"kode_outlet"`
		Force      bool    `json:"force"`
		ActorUID   *string `json:"actor_uid"`
		ActorName  *string `json:"actor_name"`
		ActorRole  *int    `json:"actor_role"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Payload JSON tidak valid"})
		return
	}
	outlet := ValidateOutletCode(req.KodeOutlet)
	if outlet == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kode_outlet tidak valid"})
		return
	}

	res, err := s.manager.ConnectForQR(outlet, req.Force, ActorInfo{
		UID:  req.ActorUID,
		Name: req.ActorName,
		Role: req.ActorRole,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	var req struct {
		KodeOutlet string  `json:"kode_outlet"`
		ActorUID   *string `json:"actor_uid"`
		ActorName  *string `json:"actor_name"`
		ActorRole  *int    `json:"actor_role"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Payload JSON tidak valid"})
		return
	}
	outlet := ValidateOutletCode(req.KodeOutlet)
	if outlet == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kode_outlet tidak valid"})
		return
	}

	res, err := s.manager.DisconnectSession(outlet, ActorInfo{
		UID:  req.ActorUID,
		Name: req.ActorName,
		Role: req.ActorRole,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	outlet := ValidateOutletCode(r.URL.Query().Get("kode_outlet"))
	if outlet == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "kode_outlet tidak valid"})
		return
	}
	writeJSON(w, http.StatusOK, s.manager.GetStatus(outlet))
}

func (s *Server) handleSendText(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	var req struct {
		KodeOutlet   string `json:"kode_outlet"`
		ChatID       string `json:"chat_id"`
		RemoteJID    string `json:"remote_jid"`
		Text         string `json:"text"`
		SentByUserID string `json:"sent_by_user_id"`
		SentByName   string `json:"sent_by_name"`
		SentByRole   int    `json:"sent_by_role"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Payload JSON tidak valid"})
		return
	}
	outlet := ValidateOutletCode(req.KodeOutlet)
	if outlet == "" || strings.TrimSpace(req.RemoteJID) == "" || strings.TrimSpace(req.Text) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Parameter kode_outlet, remote_jid, dan text wajib diisi"})
		return
	}

	res, err := s.manager.SendText(
		outlet,
		strings.TrimSpace(req.ChatID),
		strings.TrimSpace(req.RemoteJID),
		strings.TrimSpace(req.Text),
		strings.TrimSpace(req.SentByUserID),
		strings.TrimSpace(req.SentByName),
		req.SentByRole,
	)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSendMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "Method not allowed"})
		return
	}
	var req struct {
		KodeOutlet    string `json:"kode_outlet"`
		ChatID        string `json:"chat_id"`
		RemoteJID     string `json:"remote_jid"`
		MediaPath     string `json:"media_path"`
		MediaMime     string `json:"media_mime"`
		MediaFilename string `json:"media_filename"`
		Caption       string `json:"caption"`
		SentByUserID  string `json:"sent_by_user_id"`
		SentByName    string `json:"sent_by_name"`
		SentByRole    int    `json:"sent_by_role"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Payload JSON tidak valid"})
		return
	}
	outlet := ValidateOutletCode(req.KodeOutlet)
	if outlet == "" || strings.TrimSpace(req.RemoteJID) == "" || strings.TrimSpace(req.MediaPath) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "Parameter kode_outlet, remote_jid, dan media_path wajib diisi"})
		return
	}
	if !strings.HasPrefix(req.MediaPath, outlet+"/") || strings.Contains(req.MediaPath, "..") {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "Path media tidak valid untuk outlet ini"})
		return
	}

	res, err := s.manager.SendMedia(
		outlet,
		strings.TrimSpace(req.ChatID),
		strings.TrimSpace(req.RemoteJID),
		strings.TrimSpace(req.MediaPath),
		strings.TrimSpace(req.MediaMime),
		strings.TrimSpace(req.MediaFilename),
		strings.TrimSpace(req.Caption),
		strings.TrimSpace(req.SentByUserID),
		strings.TrimSpace(req.SentByName),
		req.SentByRole,
	)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}
