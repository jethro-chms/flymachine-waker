package agent

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// The test binary doubles as the commands under test (status and stop
// commands): helperArgv(t, mode) runs TestHelperProcess in a child process.

const helperEnv = "FLYMACHINE_WAKER_TEST_HELPER"

func helperArgv(t *testing.T, mode string) []string {
	t.Helper()
	t.Setenv(helperEnv, "1")
	return []string{os.Args[0], "-test.run=^TestHelperProcess$", "--", mode}
}

func TestHelperProcess(t *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		return
	}
	mode := os.Args[len(os.Args)-1]
	switch mode {
	case "good":
		fmt.Println(`{"next_due_at": "2026-12-11T05:00:00Z", "queued": 1, "running": 0, "problems": ["backup_failed"]}`)
	case "idle":
		fmt.Println(`{"next_due_at": null, "queued": 0, "running": 0, "problems": []}`)
	case "junk":
		fmt.Println(`Warning: something PHP-ish`)
	case "fail":
		fmt.Fprintln(os.Stderr, "database unreachable")
		os.Exit(3)
	case "hang":
		time.Sleep(time.Minute)
	case "ok":
	}
	os.Exit(0)
}
