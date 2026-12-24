package config

import "time"

const DefaultCoderTimeout = 30 * time.Minute

const maxCoderTimeoutMinutes = 24 * 60

func (c *Config) EffectiveCoderTimeout() time.Duration {
	if c.CoderTimeout <= 0 {
		return DefaultCoderTimeout
	}
	return time.Duration(c.CoderTimeout) * time.Minute
}
