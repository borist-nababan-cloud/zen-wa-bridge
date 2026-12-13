package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Config struct {
	Port                    string
	DataDir                 string
	SessionsDir             string
	BridgeSecret            string
	SupabaseURL             string
	SupabaseServiceRoleKey  string
	MaxMediaBytes           int64
	DeviceOSName            string
	StorageBucket           string
	MaxOutboundPerMinOutlet int
}

func LoadConfig() (*Config, error) {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8085"
	}

	dataDir := strings.TrimSpace(os.Getenv("DATA_DIR"))
	if dataDir == "" {
		dataDir = "/data"
	}

	bridgeSecret := strings.TrimSpace(os.Getenv("BRIDGE_SECRET"))
	if bridgeSecret == "" {
		return nil, fmt.Errorf("BRIDGE_SECRET is required")
	}

	supabaseURL := strings.TrimRight(strings.TrimSpace(os.Getenv("SUPABASE_URL")), "/")
	if supabaseURL == "" {
		return nil, fmt.Errorf("SUPABASE_URL is required")
	}

	serviceKey := strings.TrimSpace(os.Getenv("SUPABASE_SERVICE_ROLE_KEY"))
	if serviceKey == "" {
		serviceKey = strings.TrimSpace(os.Getenv("SUPABASE_SECRET_KEY"))
	}
	if serviceKey == "" {
		return nil, fmt.Errorf("SUPABASE_SERVICE_ROLE_KEY (or SUPABASE_SECRET_KEY) is required")
	}

	maxMedia := int64(5 * 1024 * 1024)
	if raw := strings.TrimSpace(os.Getenv("MAX_MEDIA_BYTES")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			maxMedia = parsed
		}
	}

	deviceOS := strings.TrimSpace(os.Getenv("DEVICE_OS_NAME"))
	if deviceOS == "" {
		deviceOS = "Zen WHM CRM"
	}

	bucket := strings.TrimSpace(os.Getenv("WA_STORAGE_BUCKET"))
	if bucket == "" {
		bucket = "crm-wa-media"
	}

	maxPerMin := 20
	if raw := strings.TrimSpace(os.Getenv("MAX_OUTBOUND_PER_MIN")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			maxPerMin = parsed
		}
	}

	sessionsDir := filepath.Join(dataDir, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o750); err != nil {
		return nil, fmt.Errorf("failed to create sessions dir %s: %w", sessionsDir, err)
	}

	return &Config{
		Port:                    port,
		DataDir:                 dataDir,
		SessionsDir:             sessionsDir,
		BridgeSecret:            bridgeSecret,
		SupabaseURL:             supabaseURL,
		SupabaseServiceRoleKey:  serviceKey,
		MaxMediaBytes:           maxMedia,
		DeviceOSName:            deviceOS,
		StorageBucket:           bucket,
		MaxOutboundPerMinOutlet: maxPerMin,
	}, nil
}
