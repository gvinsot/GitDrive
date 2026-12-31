package service

import (
	"math"
	"testing"
	"time"
)

func TestDelay(t *testing.T) {
	for _, tt := range []struct {
		asked, failures int
		want            time.Duration
	}{
		{0, 0, 5 * time.Second},
		{60, 0, time.Minute},
		{60, 2, 4 * time.Minute},
		{60, 9, maxDelay},
		{3600, 0, time.Hour}, // What a provider asks is never shortened.
		{3600, 5, time.Hour},
		{math.MaxInt, math.MaxInt, 7 * 24 * time.Hour},
	} {
		if got := delay(&Error{RetryAfter: tt.asked}, tt.failures); got != tt.want {
			t.Errorf("delay(%d, %d) = %v, want %v", tt.asked, tt.failures, got, tt.want)
		}
	}
}
