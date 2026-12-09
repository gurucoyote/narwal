package narwal

import (
	"strings"
	"testing"
	"time"
)

func TestParseHealthcheckShellAndExec(t *testing.T) {
	hc, err := parseHealthcheck("CMD-SHELL wget -qO- localhost/health || exit 1", 3)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(hc.Test, "|") != "CMD-SHELL|wget -qO- localhost/health || exit 1" {
		t.Fatalf("shell form = %#v", hc.Test)
	}

	hc, err = parseHealthcheck(`--interval=5s --timeout=2s --start-period=10s --start-interval=1s --retries=4 CMD ["pg_isready","-U","db"]`, 4)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(hc.Test, "|") != `CMD|pg_isready|-U|db` {
		t.Fatalf("exec form = %#v", hc.Test)
	}
	if hc.Interval != 5*time.Second || hc.Timeout != 2*time.Second ||
		hc.StartPeriod != 10*time.Second || hc.StartInterval != time.Second || hc.Retries != 4 {
		t.Fatalf("options = %#v", hc)
	}

	// Docker's plain CMD is the shell form: the text goes through /bin/sh.
	hc, err = parseHealthcheck("CMD test -f /bereit", 5)
	if err != nil {
		t.Fatal(err)
	}
	if hc.Test[0] != "CMD-SHELL" || hc.Test[1] != "test -f /bereit" {
		t.Fatalf("bare CMD = %#v", hc.Test)
	}

	hc, err = parseHealthcheck("NONE", 6)
	if err != nil || hc.Test[0] != "NONE" {
		t.Fatalf("NONE = %#v, %v", hc, err)
	}
}

func TestParseHealthcheckRefusesInsteadOfGuessing(t *testing.T) {
	cases := map[string]string{
		"--bogus=1 CMD true":     "does not know the option",
		"--retries=0 CMD true":   "positive number",
		"--interval=0s CMD true": "greater than 0",
		"CMD":                    "needs a command",
		"CMD [\"\"]":             "non-empty array",
		"RUN true":               "needs CMD, CMD-SHELL or NONE",
		"":                       "needs CMD, CMD-SHELL or NONE",
		"--interval=5 CMD true":  "not a duration",
	}
	for in, want := range cases {
		if _, err := parseHealthcheck(in, 7); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", in, err, want)
		}
	}
}

func TestHealthFromFlagsOverridesImage(t *testing.T) {
	img := &imageHealthcheck{Test: []string{"CMD-SHELL", "true"}, Interval: 10 * time.Second, Retries: 2}

	// No flag: the image's own check, with Docker's defaults for the rest.
	h, err := healthFromFlags(healthSpecFromImage(img), "", false, 0, 0, 0, 0, 0, false, false)
	if err != nil {
		t.Fatal(err)
	}
	got := h.withDefaults()
	if got.Interval != 10*time.Second || got.Timeout != defaultHealthTimeout || got.Retries != 2 {
		t.Fatalf("inherited = %#v", got)
	}

	// The interval flag wins, the image's test stays.
	h, err = healthFromFlags(healthSpecFromImage(img), "", false, 2*time.Second, 0, 0, 0, 0, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if h.Interval != 2*time.Second || h.Test[1] != "true" {
		t.Fatalf("override = %#v", h)
	}

	// --health-cmd replaces the test.
	h, err = healthFromFlags(healthSpecFromImage(img), "test -f /x", true, 0, 0, 0, 0, 0, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if h.Test[0] != "CMD-SHELL" || h.Test[1] != "test -f /x" {
		t.Fatalf("flag test = %#v", h.Test)
	}

	// An image without a check plus a timing flag is refused, not ignored.
	if _, err := healthFromFlags(nil, "", false, time.Second, 0, 0, 0, 0, false, false); err == nil {
		t.Fatal("timing without a check must be refused")
	}

	// NONE switches the image's check off, and then timing flags are refused too.
	h, err = healthFromFlags(healthSpecFromImage(img), "NONE", true, 0, 0, 0, 0, 0, false, false)
	if err != nil || h.enabled() {
		t.Fatalf("NONE = %#v, %v", h, err)
	}
	if _, err := healthFromFlags(nil, "", false, 0, 0, 0, 0, 0, false, true); err != nil {
		t.Fatalf("--no-healthcheck alone = %v", err)
	}
	if _, err := healthFromFlags(nil, "true", true, 0, 0, 0, 0, 0, false, true); err == nil {
		t.Fatal("--no-healthcheck with --health-cmd must be refused")
	}
}
