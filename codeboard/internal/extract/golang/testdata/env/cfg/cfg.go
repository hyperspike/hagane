// Package cfg reads settings from the environment.
package cfg

import (
	"os"
	"strconv"
	"time"
)

const tokenVar = "APP_TOKEN"

// Settings are read at startup.
type Settings struct {
	URL     string
	Token   string
	Timeout time.Duration
	Debug   bool
}

// Load reads the settings.
func Load() Settings {
	s := Settings{URL: os.Getenv("APP_URL"), Token: os.Getenv(tokenVar)}
	if _, ok := os.LookupEnv("APP_DEBUG"); ok {
		s.Debug = true
	}
	for name, dst := range map[string]*time.Duration{"APP_TIMEOUT": &s.Timeout} {
		*dst, _ = time.ParseDuration(os.Getenv(name))
	}
	s.Timeout = Duration("APP_TIMEOUT_DEFAULT", time.Second)
	return s
}

// Duration reads a duration, passing key straight to os.Getenv.
func Duration(key string, def time.Duration) time.Duration {
	d, err := time.ParseDuration(os.Getenv(key))
	if err != nil {
		return def
	}
	return d
}

// Reader reads integers.
type Reader struct{}

// Int is a method wrapper.
func (Reader) Int(key string) int {
	n, _ := strconv.Atoi(os.Getenv(key))
	return n
}

// Ports uses the method wrapper.
func Ports() int { return Reader{}.Int("APP_PORT") }

// Export sets a variable for child processes.
func Export() { _ = os.Setenv("APP_CHILD", "1") }

// NotEnv mentions an upper-case string without reading the environment.
func NotEnv() string { return "APP_NOT_A_VARIABLE" }
