package config

import (
	"fmt"
	"math"
	"time"
)

const maxPollSeconds = math.MaxInt64 / int64(time.Second)

func validPollInterval(seconds int) bool {
	return seconds >= 1 && int64(seconds) <= maxPollSeconds
}

func (c *Config) PollDuration() (time.Duration, error) {
	seconds := c.EffectivePollInterval()
	if !validPollInterval(seconds) {
		return 0, fmt.Errorf("poll_interval %d exceeds the maximum of %d seconds", seconds, maxPollSeconds)
	}
	return time.Duration(seconds) * time.Second, nil
}
