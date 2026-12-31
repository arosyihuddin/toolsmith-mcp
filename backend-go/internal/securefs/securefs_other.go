//go:build !linux

package securefs

import (
	"context"
	"fmt"
	"regexp"
)

type FindOptions struct {
	Pattern    string
	Type       string
	Hidden     bool
	MaxResults int
	MaxDepth   *int
	Matcher    *regexp.Regexp
}

func ReadFile(path string) ([]byte, error) {
	return nil, fmt.Errorf("secure descriptor-relative filesystem access is not implemented on this platform")
}

func WriteFileAtomic(path string, data []byte) error {
	return fmt.Errorf("secure descriptor-relative filesystem access is not implemented on this platform")
}

func Find(ctx context.Context, path string, options FindOptions) ([]string, bool, error) {
	return nil, false, fmt.Errorf("secure descriptor-relative filesystem access is not implemented on this platform")
}
