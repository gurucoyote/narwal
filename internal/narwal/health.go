package narwal

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// imageHealthcheck is Docker's Config.Healthcheck as it sits in the image's
// config blob: durations in nanoseconds, exactly as docker writes them, so a
// pulled image is read without a translation step. It is also what narwal
// build writes into an image it produces.
type imageHealthcheck struct {
	// Test keeps the form the check was written in: ["CMD", "a", "b"],
	// ["CMD-SHELL", "a && b"] or ["NONE"] to switch a check off.
	Test          []string      `json:"Test"`
	Interval      time.Duration `json:"Interval,omitempty"`
	Timeout       time.Duration `json:"Timeout,omitempty"`
	StartPeriod   time.Duration `json:"StartPeriod,omitempty"`
	StartInterval time.Duration `json:"StartInterval,omitempty"`
	Retries       int           `json:"Retries,omitempty"`
}

// healthSpec is what a box carried at start, kept in spec.json so that start,
// restart and the API read one shape. Zero durations mean "the default".
type healthSpec struct {
	Test          []string      `json:"test"`
	Interval      time.Duration `json:"interval,omitempty"`
	Timeout       time.Duration `json:"timeout,omitempty"`
	StartPeriod   time.Duration `json:"start_period,omitempty"`
	StartInterval time.Duration `json:"start_interval,omitempty"`
	Retries       int           `json:"retries,omitempty"`
}

// Docker's defaults for whatever a check leaves out.
const (
	defaultHealthInterval = 30 * time.Second
	defaultHealthTimeout  = 30 * time.Second
	defaultHealthRetries  = 3
)

// parseHealthDuration reads one --health-* duration. An empty value (the flag
// was the last word on the line) and a zero are refused: a check every 0s is a
// busy loop, and docker refuses it too.
func parseHealthDuration(flag, v string) (time.Duration, error) {
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %q is not a duration (300ms, 30s, 1m)", flag, v)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s must be greater than 0", flag)
	}
	return d, nil
}

// enabled reports whether the spec asks for a check at all. An image that says
// NONE, or a box without a test, has none - and then nothing is run and no
// status is written, instead of a silent "healthy".
func (h *healthSpec) enabled() bool {
	if h == nil || len(h.Test) == 0 || h.Test[0] == "NONE" || h.Test[0] == "none" {
		return false
	}
	return true
}

// withDefaults fills what the image or the caller left out, the way Docker
// does: 30s interval, 30s timeout, 3 retries, no start period.
func (h healthSpec) withDefaults() healthSpec {
	if h.Interval <= 0 {
		h.Interval = defaultHealthInterval
	}
	if h.Timeout <= 0 {
		h.Timeout = defaultHealthTimeout
	}
	if h.Retries <= 0 {
		h.Retries = defaultHealthRetries
	}
	if h.StartPeriod < 0 {
		h.StartPeriod = 0
	}
	return h
}

// healthSpecFromImage turns the image's config into a box spec. The form of the
// test is carried over unchanged: a CMD form is exec'd directly, which is what
// an image without a shell (distroless, FROM scratch) needs.
func healthSpecFromImage(h *imageHealthcheck) *healthSpec {
	if h == nil || len(h.Test) == 0 {
		return nil
	}
	return &healthSpec{
		Test:          append([]string{}, h.Test...),
		Interval:      h.Interval,
		Timeout:       h.Timeout,
		StartPeriod:   h.StartPeriod,
		StartInterval: h.StartInterval,
		Retries:       h.Retries,
	}
}

// healthFromFlags applies the command line on top of the image's definition.
// Each flag overrides its field only; set says the caller named at least one,
// so a timing flag without any check can be refused instead of silently
// ignored.
func healthFromFlags(base *healthSpec, cmd string, cmdSet bool, interval, timeout, startPeriod, startInterval time.Duration, retries int, retriesSet, noCheck bool) (*healthSpec, error) {
	anyTiming := interval > 0 || timeout > 0 || startPeriod > 0 || startInterval > 0 || retriesSet
	if noCheck {
		if cmdSet || anyTiming {
			return nil, fmt.Errorf("--no-healthcheck cannot be combined with --health-* options")
		}
		return nil, nil
	}
	h := base
	if h == nil {
		h = &healthSpec{}
	} else {
		cp := *h
		cp.Test = append([]string{}, h.Test...)
		h = &cp
	}
	if cmdSet {
		switch {
		case cmd == "" || strings.EqualFold(cmd, "NONE"):
			h.Test = []string{"NONE"}
		case strings.HasPrefix(strings.TrimSpace(cmd), "["):
			// The exec form a caller writes as a JSON array, as docker allows.
			var arr []string
			if err := json.Unmarshal([]byte(cmd), &arr); err != nil || len(arr) == 0 || arr[0] == "" {
				return nil, fmt.Errorf("--health-cmd %q: the JSON form needs a non-empty array of strings", cmd)
			}
			h.Test = append([]string{"CMD"}, arr...)
		default:
			// The word as typed runs through /bin/sh, like docker's shell form.
			h.Test = []string{"CMD-SHELL", cmd}
		}
	}
	if !h.enabled() {
		if anyTiming {
			return nil, fmt.Errorf("--health-interval and friends need a healthcheck: the image has none and --health-cmd is missing")
		}
		return nil, nil
	}
	if interval > 0 {
		h.Interval = interval
	}
	if timeout > 0 {
		h.Timeout = timeout
	}
	if startPeriod > 0 {
		h.StartPeriod = startPeriod
	}
	if startInterval > 0 {
		h.StartInterval = startInterval
	}
	if retriesSet {
		h.Retries = retries
	}
	if h.Interval < 0 || h.Timeout < 0 || h.StartPeriod < 0 || h.StartInterval < 0 {
		return nil, fmt.Errorf("healthcheck durations cannot be negative")
	}
	return h, nil
}

// parseHealthcheck reads a Dockerfile's HEALTHCHECK argument: the options, then
// CMD or CMD-SHELL, or the single word NONE. The shell form keeps its exact
// text, the exec form is a JSON array like docker's.
func parseHealthcheck(args string, line int) (*imageHealthcheck, error) {
	s := strings.TrimSpace(args)
	if strings.EqualFold(s, "NONE") {
		return &imageHealthcheck{Test: []string{"NONE"}}, nil
	}
	hc := &imageHealthcheck{}
	rest := s
	for {
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return nil, fmt.Errorf("line %d: HEALTHCHECK needs CMD, CMD-SHELL or NONE", line)
		}
		if !strings.HasPrefix(rest, "--") {
			break
		}
		opt := rest
		if i := strings.IndexAny(rest, " \t"); i >= 0 {
			opt, rest = rest[:i], rest[i+1:]
		} else {
			rest = ""
		}
		name, value, ok := strings.Cut(opt, "=")
		if !ok {
			return nil, fmt.Errorf("line %d: HEALTHCHECK option %q needs a value (--name=value)", line, opt)
		}
		dur := func() (time.Duration, error) {
			d, err := time.ParseDuration(value)
			if err != nil {
				return 0, fmt.Errorf("line %d: HEALTHCHECK %s: %q is not a duration (300ms, 30s, 1m)", line, name, value)
			}
			if d <= 0 {
				return 0, fmt.Errorf("line %d: HEALTHCHECK %s must be greater than 0", line, name)
			}
			return d, nil
		}
		var err error
		switch name {
		case "--interval":
			hc.Interval, err = dur()
		case "--timeout":
			hc.Timeout, err = dur()
		case "--start-period":
			d, e := time.ParseDuration(value)
			if e != nil || d < 0 {
				err = fmt.Errorf("line %d: HEALTHCHECK --start-period: %q is not a duration", line, value)
			} else {
				hc.StartPeriod = d
			}
		case "--start-interval":
			hc.StartInterval, err = dur()
		case "--retries":
			n, e := strconv.Atoi(value)
			if e != nil || n <= 0 {
				err = fmt.Errorf("line %d: HEALTHCHECK --retries needs a positive number, not %q", line, value)
			} else {
				hc.Retries = n
			}
		default:
			err = fmt.Errorf("line %d: HEALTHCHECK does not know the option %q (--interval, --timeout, --start-period, --start-interval, --retries)", line, name)
		}
		if err != nil {
			return nil, err
		}
	}
	keyword := rest
	if i := strings.IndexAny(rest, " \t"); i >= 0 {
		keyword, rest = rest[:i], strings.TrimSpace(rest[i+1:])
	} else {
		rest = ""
	}
	switch strings.ToUpper(keyword) {
	case "CMD":
		if rest == "" {
			return nil, fmt.Errorf("line %d: HEALTHCHECK CMD needs a command", line)
		}
		if strings.HasPrefix(rest, "[") {
			var arr []string
			if err := json.Unmarshal([]byte(rest), &arr); err != nil || len(arr) == 0 || arr[0] == "" {
				return nil, fmt.Errorf("line %d: HEALTHCHECK CMD: the JSON form needs a non-empty array of strings", line)
			}
			hc.Test = append([]string{"CMD"}, arr...)
			return hc, nil
		}
		// Docker's shell form: the text after CMD runs through /bin/sh.
		hc.Test = []string{"CMD-SHELL", rest}
		return hc, nil
	case "CMD-SHELL":
		if rest == "" {
			return nil, fmt.Errorf("line %d: HEALTHCHECK CMD-SHELL needs a command", line)
		}
		hc.Test = []string{"CMD-SHELL", rest}
		return hc, nil
	}
	return nil, fmt.Errorf("line %d: HEALTHCHECK needs CMD, CMD-SHELL or NONE, not %q", line, keyword)
}
