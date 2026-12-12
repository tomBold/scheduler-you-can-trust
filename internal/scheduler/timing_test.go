package scheduler

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"scheduler-you-can-trust/internal/store"
)

const newYork = "America/New_York"

func cronIn(timezone, expression string) store.Definition {
	return store.Definition{Cron: expression, Timezone: timezone, Command: "true"}
}

func every(interval string) store.Definition {
	return store.Definition{Interval: interval, Timezone: "UTC", Command: "true"}
}

func utc(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, time.UTC)
}

func nextDueTimes(t *testing.T, def store.Definition, after time.Time, count int) []time.Time {
	t.Helper()
	times := make([]time.Time, 0, count)
	for range count {
		next, err := NextDue(def, after)
		require.NoError(t, err)
		times = append(times, next)
		after = next
	}
	return times
}

func TestCronFiresAtTheWallClockTimeOfItsOwnTimezone(t *testing.T) {
	sixInTheMorningInTokyo := cronIn("Asia/Tokyo", "0 6 * * *")

	next, err := NextDue(sixInTheMorningInTokyo, utc(2026, time.July, 1, 0, 0))

	require.NoError(t, err)
	assert.Equal(t, utc(2026, time.July, 1, 21, 0), next)
}

func TestCronIgnoresTheTimezoneOfTheClockValueItIsGiven(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	require.NoError(t, err)
	def := cronIn("Asia/Tokyo", "0 6 * * *")
	instant := utc(2026, time.July, 1, 0, 0)

	fromUTC, err := NextDue(def, instant)
	require.NoError(t, err)
	fromBerlin, err := NextDue(def, instant.In(berlin))
	require.NoError(t, err)

	assert.Equal(t, fromUTC, fromBerlin)
}

func TestLocalTimeThatDoesNotExistOnSpringForwardIsSkippedThatDay(t *testing.T) {
	halfPastTwo := cronIn(newYork, "30 2 * * *")
	dayBeforeClocksChange := utc(2026, time.March, 7, 5, 0)

	got := nextDueTimes(t, halfPastTwo, dayBeforeClocksChange, 2)

	assert.Equal(t, []time.Time{
		utc(2026, time.March, 7, 7, 30),
		utc(2026, time.March, 9, 6, 30),
	}, got)
}

func TestLocalTimeThatHappensTwiceOnFallBackIsDueTwice(t *testing.T) {
	halfPastOne := cronIn(newYork, "30 1 * * *")
	dayBeforeClocksChange := utc(2026, time.October, 31, 6, 0)

	got := nextDueTimes(t, halfPastOne, dayBeforeClocksChange, 3)

	assert.Equal(t, []time.Time{
		utc(2026, time.November, 1, 5, 30),
		utc(2026, time.November, 1, 6, 30),
		utc(2026, time.November, 2, 6, 30),
	}, got)
}

func TestIntervalIsCountedFromThePreviousDueTime(t *testing.T) {
	previousDue := utc(2026, time.July, 1, 12, 0)

	next, err := NextDue(every("90s"), previousDue)

	require.NoError(t, err)
	assert.Equal(t, previousDue.Add(90*time.Second), next)
}

func TestValidateRejectsDefinitionsThatCannotBeScheduled(t *testing.T) {
	rejected := map[string]store.Definition{
		"no command":                 {Interval: "1m", Timezone: "UTC"},
		"neither cron nor interval":  {Timezone: "UTC", Command: "true"},
		"both cron and interval":     {Cron: "* * * * *", Interval: "1m", Timezone: "UTC", Command: "true"},
		"malformed cron":             cronIn("UTC", "not a cron"),
		"cron with its own timezone": cronIn("UTC", "CRON_TZ=Asia/Tokyo 0 6 * * *"),
		"cron shortcut":              cronIn("UTC", "@hourly"),
		"cron shortcut after spaces": cronIn("UTC", "  @daily"),
		"cron fixed delay":           cronIn("UTC", "@every 500ms"),
		"unknown timezone":           cronIn("Mars/Olympus", "0 6 * * *"),
		"machine local timezone":     cronIn("Local", "0 6 * * *"),
		"missing timezone":           cronIn("", "0 6 * * *"),
		"malformed interval":         every("soon"),
		"interval under one second":  every("500ms"),
	}
	for name, def := range rejected {
		t.Run(name, func(t *testing.T) {
			assert.Error(t, Validate(def))
		})
	}
}

func TestValidateAcceptsCronAndIntervalDefinitions(t *testing.T) {
	assert.NoError(t, Validate(cronIn(newYork, "*/5 * * * *")))
	assert.NoError(t, Validate(every("1s")))
}
