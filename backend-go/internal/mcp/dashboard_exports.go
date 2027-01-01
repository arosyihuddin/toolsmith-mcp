package mcp

// Shared with the HTTP Console API so both entry points apply the same rules.

// RedactSecrets masks credentials before project text is stored.
func RedactSecrets(value string) string { return redactProjectSecrets(value) }

// ValidateShortcut reports whether the keyboard backend accepts a combination.
func ValidateShortcut(keys string) error {
	_, _, err := parseShortcutKeys(keys)
	return err
}
