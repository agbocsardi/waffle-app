package videos_test

import (
	"testing"
	"time"
	"waffle-app/internal/videos"
)

func TestRateLimiter_AllowsWithinLimit(t *testing.T) {
	rl := videos.NewRateLimiter(2, time.Hour)

	if !rl.Allow("alice") {
		t.Fatal("first upload should be allowed")
	}
	if !rl.Allow("alice") {
		t.Fatal("second upload should be allowed")
	}
}

func TestRateLimiter_BlocksOverLimit(t *testing.T) {
	rl := videos.NewRateLimiter(2, time.Hour)

	rl.Allow("alice")
	rl.Allow("alice")

	if rl.Allow("alice") {
		t.Fatal("third upload should be blocked")
	}
}

func TestRateLimiter_TracksUsersIndependently(t *testing.T) {
	rl := videos.NewRateLimiter(1, time.Hour)

	if !rl.Allow("alice") {
		t.Fatal("alice's first upload should be allowed")
	}
	if !rl.Allow("bob") {
		t.Fatal("bob's first upload should be allowed")
	}
	if rl.Allow("alice") {
		t.Fatal("alice's second upload should be blocked")
	}
}

func TestRateLimiter_WindowSlides(t *testing.T) {
	rl := videos.NewRateLimiter(1, 50*time.Millisecond)

	if !rl.Allow("alice") {
		t.Fatal("first upload should be allowed")
	}
	if rl.Allow("alice") {
		t.Fatal("second upload should be blocked")
	}

	time.Sleep(60 * time.Millisecond)

	if !rl.Allow("alice") {
		t.Fatal("upload after window expires should be allowed")
	}
}
