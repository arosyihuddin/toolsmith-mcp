package cli

import (
	"bytes"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

type userConfig struct {
	Server struct {
		Host      string `yaml:"host"`
		Port      int    `yaml:"port"`
		Path      string `yaml:"path"`
		Transport string `yaml:"transport"`
	} `yaml:"server"`
	Security struct {
		APIToken            string `yaml:"api_token"`
		EncryptionKey       string `yaml:"encryption_key"`
		LegacyEncryptionKey string `yaml:"sudo_encryption_key"`
	} `yaml:"security"`
	OAuth struct {
		PublicURL string `yaml:"public_url"`
		Username  string `yaml:"username"`
		Password  string `yaml:"password"`
	} `yaml:"oauth"`
	Logging struct {
		Level     string `yaml:"level"`
		Directory string `yaml:"directory"`
	} `yaml:"logging"`
}

func LoadConfig(path string) (userConfig, error) {
	var config userConfig
	data, err := os.ReadFile(path)
	if err != nil {
		return config, err
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return config, fmt.Errorf("parse Toolsmith config %s: %w", path, err)
	}
	return config, nil
}

func ApplyConfig(path string) error {
	config, err := LoadConfig(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	setDefault := func(key, value string) {
		if _, exists := os.LookupEnv(key); !exists && value != "" {
			_ = os.Setenv(key, value)
		}
	}
	setDefault("MCP_HTTP_HOST", config.Server.Host)
	if config.Server.Port > 0 {
		setDefault("MCP_HTTP_PORT", fmt.Sprint(config.Server.Port))
	}
	setDefault("MCP_HTTP_PATH", config.Server.Path)
	setDefault("MCP_TRANSPORT", config.Server.Transport)
	setDefault("TOOLSMITH_API_TOKEN", config.Security.APIToken)
	key := config.Security.EncryptionKey
	if key == "" {
		key = config.Security.LegacyEncryptionKey
	}
	setDefault("TOOLSMITH_ENCRYPTION_KEY", key)
	setDefault("MCP_PUBLIC_URL", config.OAuth.PublicURL)
	setDefault("TOOLSMITH_OAUTH_USERNAME", config.OAuth.Username)
	setDefault("TOOLSMITH_OAUTH_PASSWORD", config.OAuth.Password)
	setDefault("LOG_LEVEL", config.Logging.Level)
	setDefault("TOOLSMITH_LOG_DIR", config.Logging.Directory)
	return nil
}

// updateAPIToken changes only security.api_token and preserves the rest of the YAML document.
func updateAPIToken(path, token string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return fmt.Errorf("parse Toolsmith config %s: %w", path, err)
	}
	if len(document.Content) == 0 || document.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("invalid Toolsmith config: expected a YAML mapping")
	}
	root := document.Content[0]
	mappingValue := func(mapping *yaml.Node, key string) *yaml.Node {
		for i := 0; i+1 < len(mapping.Content); i += 2 {
			if mapping.Content[i].Value == key {
				return mapping.Content[i+1]
			}
		}
		return nil
	}
	security := mappingValue(root, "security")
	if security == nil {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "security"}, &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"})
		security = root.Content[len(root.Content)-1]
	}
	if security.Kind != yaml.MappingNode {
		return fmt.Errorf("invalid Toolsmith config: security must be a mapping")
	}
	apiToken := mappingValue(security, "api_token")
	if apiToken == nil {
		security.Content = append(security.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "api_token"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: token})
	} else {
		apiToken.Kind, apiToken.Tag, apiToken.Value, apiToken.Content = yaml.ScalarNode, "!!str", token, nil
	}
	var output bytes.Buffer
	encoder := yaml.NewEncoder(&output)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		return err
	}
	if err := encoder.Close(); err != nil {
		return err
	}
	return writeAtomic(path, output.Bytes(), 0o600)
}
