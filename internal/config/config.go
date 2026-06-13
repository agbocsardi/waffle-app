package config

import (
	"os"
	"strconv"
)

type Config struct {
	Addr             string
	DBPath           string
	VideosDir        string
	PublicURL        string
	SecureCookies    bool
	SessionMaxAge    int
	TranscodeWorkers int
	TranscodeQueue   int
}

func Load() Config {
	return Config{
		Addr:             envString("WAFFLE_ADDR", ":8080"),
		DBPath:           envString("WAFFLE_DB", "./waffle.db"),
		VideosDir:        envString("WAFFLE_VIDEOS_DIR", "./videos"),
		PublicURL:        envString("WAFFLE_PUBLIC_URL", ""),
		SecureCookies:    envBool("WAFFLE_SECURE_COOKIES", false),
		SessionMaxAge:    envInt("WAFFLE_SESSION_MAX_AGE", 30*24*60*60), // 30 days
		TranscodeWorkers: envInt("WAFFLE_TRANSCODE_WORKERS", 2),
		TranscodeQueue:   envInt("WAFFLE_TRANSCODE_QUEUE", 10),
	}
}

func envString(name, fallback string) string {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	return value
}

func envBool(name string, fallback bool) bool {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envInt(name string, fallback int) int {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}
