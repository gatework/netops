package bootstrap_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gatework/netops/v2/bootstrap"
)

func TestHistorySettings(t *testing.T) {
	t.Parallel()
	e := bootstrap.Env{App: "netops", Environ: map[string]string{"GATEWORK_HOME": t.TempDir(), "GATEWORK_ENVIRONMENT": "lab"}}
	dir := e.Paths("").Config()
	if err := os.Chmod(e.DataRoot(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.DataRoot(), "gatework.yml"), []byte("layout_version: 4\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		body        string
		full, daily int
	}{
		{"{}", 7, 30},
		{"{history: {full_days: 4}}", 4, 30},
		{"{history: {daily_days: 60}}", 7, 60},
		{"{history: {full_days: 15, daily_days: 15}}", 15, 15},
		{"{history: {full_days: 0}}", 0, 0},
		{"{history: {daily_days: 0}}", 0, 0},
		{"{history: {full_days: 1.5}}", 0, 0},
		{"{history: {full_days: 16, daily_days: 15}}", 0, 0},
		{"{history: {daily_days: 36501}}", 0, 0},
		{"{history: {days: 4}}", 0, 0},
	} {
		if err := os.WriteFile(filepath.Join(dir, "environment.yml"), []byte(tc.body), 0600); err != nil {
			t.Fatal(err)
		}
		_, _, profile, err := e.SuiteProfile(t.Context(), "", "")
		if tc.full == 0 {
			if !errors.Is(err, bootstrap.ErrConfig) {
				t.Errorf("accepted invalid policy %s: %v", tc.body, err)
			}
			continue
		}
		if err != nil || profile == nil {
			t.Fatal(err)
		}
		full, daily, err := profile.History.Days()
		if err != nil || full != tc.full || daily != tc.daily {
			t.Fatalf("%s: %d/%d %v", tc.body, full, daily, err)
		}
	}
}
