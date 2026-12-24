package main

// Exercise accept and reject separately from retry timing.

func (rl *RateLimiter) Allow(key string) bool {
	return rl.admit(key) == 0
}
