package job_test

import (
	"testing"
	"time"

	"github.com/gatework/netops/v2/job"
)

func TestAlignedSchedule(t *testing.T) {
	t.Parallel()
	s, err := job.Aligned(48*time.Hour, 73*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	first := s.Next(time.Date(2026, 1, 30, 2, 0, 0, 0, time.UTC))
	if first.Hour() != 1 || first.Minute() != 13 {
		t.Fatal(first)
	}
	for _, d := range []time.Duration{0, 4 * time.Hour, 48*time.Hour - time.Nanosecond} {
		if got := s.Next(first.Add(d)); got.Sub(first) != 48*time.Hour {
			t.Fatal(got)
		}
	}
	if got := s.Next(first.Add(50 * time.Hour)); got.Sub(first) != 96*time.Hour {
		t.Fatal(got)
	}
	if _, err = job.Aligned(time.Minute, time.Minute); err == nil {
		t.Fatal("offset outside interval")
	}
}
