package httpserver

import (
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// configuredAPIToken gives an explicit environment value precedence, then falls
// back to security.api_token in TOOLSMITH_CONFIG. It never logs credential data.
func configuredAPIToken() string {
	if token := strings.TrimSpace(os.Getenv("TOOLSMITH_API_TOKEN")); token != "" {
		return token
	}
	path := strings.TrimSpace(os.Getenv("TOOLSMITH_CONFIG"))
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var config struct {
		Security struct {
			APIToken string `yaml:"api_token"`
		} `yaml:"security"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return ""
	}
	return strings.TrimSpace(config.Security.APIToken)
}
