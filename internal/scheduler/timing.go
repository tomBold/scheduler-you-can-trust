package scheduler

import (
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"

	"scheduler-you-can-trust/internal/store"
)

const (
	DefaultTimezone = "UTC"
	MinimumInterval = time.Second
)

func Now() time.Time {
	return time.Now().UTC().Truncate(time.Millisecond)
}

func Validate(def store.Definition) error {
	if strings.TrimSpace(def.Command) == "" {
		return errors.New("command is required")
	}
	if (def.Cron == "") == (def.Interval == "") {
		return errors.New("exactly one of cron or interval is required")
	}
	if err := validateTimezone(def.Timezone); err != nil {
		return err
	}
	if def.Cron != "" {
		_, err := parseCronInItsTimezone(def)
		return err
	}
	_, err := parseInterval(def.Interval)
	return err
}

func NextDue(def store.Definition, after time.Time) (time.Time, error) {
	if def.Cron == "" {
		interval, err := parseInterval(def.Interval)
		if err != nil {
			return time.Time{}, err
		}
		return after.Add(interval), nil
	}

	schedule, err := parseCronInItsTimezone(def)
	if err != nil {
		return time.Time{}, err
	}
	next := schedule.Next(after)
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("cron %q never fires", def.Cron)
	}
	return next.UTC(), nil
}

func validateTimezone(name string) error {
	if name == "" || name == "Local" {
		return errors.New("timezone must be an IANA name such as UTC or Europe/Berlin")
	}
	if _, err := time.LoadLocation(name); err != nil {
		return fmt.Errorf("unknown timezone %q", name)
	}
	return nil
}

func parseCronInItsTimezone(def store.Definition) (cron.Schedule, error) {
	if strings.HasPrefix(def.Cron, "TZ=") || strings.HasPrefix(def.Cron, "CRON_TZ=") {
		return nil, errors.New("cron must not carry its own timezone; use the timezone field")
	}
	if strings.HasPrefix(strings.TrimSpace(def.Cron), "@") {
		return nil, errors.New("cron must be a five-field expression; shortcuts such as @hourly or @every are not accepted, use interval for a fixed delay")
	}
	schedule, err := cron.ParseStandard("CRON_TZ=" + def.Timezone + " " + def.Cron)
	if err != nil {
		return nil, fmt.Errorf("invalid cron %q: %w", def.Cron, err)
	}
	return schedule, nil
}

func parseInterval(text string) (time.Duration, error) {
	interval, err := time.ParseDuration(text)
	if err != nil {
		return 0, fmt.Errorf("invalid interval %q: use a duration such as 30s, 5m or 1h", text)
	}
	if interval < MinimumInterval {
		return 0, fmt.Errorf("interval %q is shorter than the minimum of %s", text, MinimumInterval)
	}
	return interval, nil
}
