package daemon

import (
	"testing"
	"time"
)

func TestAFailedLaravelCLIInstallIsRetriedLaterAndLater(t *testing.T) {
	for n, want := range map[int]time.Duration{1: time.Minute, 2: 2 * time.Minute, 5: 16 * time.Minute, 7: time.Hour, 40: time.Hour} {
		if got := laravelRetry(n); got != want {
			t.Errorf("after %d failures: %v, want %v", n, got, want)
		}
	}
}
