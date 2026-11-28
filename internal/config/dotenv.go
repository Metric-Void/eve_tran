package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/joho/godotenv"
)

// LoadDotEnv loads an optional .env beside the configuration file once at startup.
// Existing process environment variables take precedence, including empty values.
// Compose injects credentials itself and disables file loading in the container.
func LoadDotEnv(configPath string) error {
	if value := os.Getenv("EVE_TRAN_DOTENV"); value == "0" || strings.EqualFold(value, "false") {
		return nil
	}
	err := godotenv.Load(filepath.Join(filepath.Dir(configPath), ".env"))
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	// Parse errors can include the offending line, which may contain a credential.
	return errors.New("could not load .env beside configuration; check its syntax and read permissions")
}
