// Package config reads settings through viper.
package config

import (
	"strings"
	"time"

	"github.com/spf13/viper"
)

const keyAddr = "vault.addr"

// Conf is the program's configuration.
type Conf struct {
	v *viper.Viper
}

// Init sets up environment lookups.
func Init() {
	viper.SetEnvPrefix("voucher")
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	viper.AutomaticEnv()
	viper.SetDefault("vault.crl_refresh", "5m")
	_ = viper.BindEnv("db.url", "DATABASE_URL")
}

// CRLRefresh is how often the CRL is fetched.
func CRLRefresh() time.Duration { return viper.GetDuration("vault.crl_refresh") }

// Addr reads a constant key.
func Addr() string { return viper.GetString(keyAddr) }

// Log reads through a Sub.
func (c *Conf) Log() string {
	sub := c.v.Sub("log")
	return sub.GetString("level") + c.v.GetString("log-format")
}

// DBURL is bound explicitly.
func DBURL() string { return viper.GetString("db.url") }

func dur(key string) time.Duration { return viper.GetDuration(key) }

// Timeout reads through a wrapper.
func Timeout() time.Duration { return dur("http.timeout") }

// Instance returns a fresh viper.
func Instance() *viper.Viper { return viper.New() }

// Port reads from a returned instance.
func Port() int { return Instance().GetInt("http.port") }
