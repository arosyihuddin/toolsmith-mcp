//go:build linux

package securefs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
)

func components(path string) ([]string, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("path must be absolute: %s", path)
	}
	clean := filepath.Clean(path)
	if clean == "/" {
		return nil, nil
	}
	parts := strings.Split(strings.TrimPrefix(clean, "/"), "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return nil, fmt.Errorf("invalid path component")
		}
	}
	return parts, nil
}

func openRoot() (int, error) {
	return syscall.Open("/", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
}

// openParent walks from / using openat + O_NOFOLLOW for every component.
// Unlike EvalSymlinks + open, this remains safe against symlink replacement races.
func openParent(path string, create bool) (int, string, error) {
	parts, err := components(path)
	if err != nil {
		return -1, "", err
	}
	if len(parts) == 0 {
		return -1, "", fmt.Errorf("path refers to filesystem root")
	}
	fd, err := openRoot()
	if err != nil {
		return -1, "", err
	}
	for _, part := range parts[:len(parts)-1] {
		next, openErr := syscall.Openat(fd, part, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if openErr != nil && create && errors.Is(openErr, syscall.ENOENT) {
			if mkdirErr := syscall.Mkdirat(fd, part, 0o755); mkdirErr != nil && !errors.Is(mkdirErr, syscall.EEXIST) {
				syscall.Close(fd)
				return -1, "", mkdirErr
			}
			next, openErr = syscall.Openat(fd, part, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		}
		if openErr != nil {
			syscall.Close(fd)
			return -1, "", fmt.Errorf("unsafe path component %q: %w", part, openErr)
		}
		syscall.Close(fd)
		fd = next
	}
	return fd, parts[len(parts)-1], nil
}

func ReadFile(path string) ([]byte, error) {
	parent, name, err := openParent(path, false)
	if err != nil {
		return nil, err
	}
	defer syscall.Close(parent)
	fd, err := syscall.Openat(parent, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", path)
	}
	return io.ReadAll(file)
}

var tempSequence atomic.Uint64

// O_PATH allows an lstat-like descriptor check without requiring read access.
const oPath = 0x200000

func existingRegularFileMode(parent int, name string) (uint32, error) {
	fd, err := syscall.Openat(parent, name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if errors.Is(err, syscall.ENOENT) {
		return 0o666, nil
	}
	if err != nil {
		return 0, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return 0, fmt.Errorf("Refusing to replace a symbolic link")
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("Target is not a regular file")
	}
	return uint32(info.Mode().Perm()), nil
}

func WriteFileAtomic(path string, data []byte) error {
	parent, name, err := openParent(path, true)
	if err != nil {
		return err
	}
	defer syscall.Close(parent)
	mode, err := existingRegularFileMode(parent, name)
	if err != nil {
		return err
	}
	tmp := "." + name + ".toolsmith-tmp-" + fmt.Sprintf("%d-%d", os.Getpid(), tempSequence.Add(1))
	fd, err := syscall.Openat(parent, tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, mode)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), tmp)
	ok := false
	defer func() {
		_ = file.Close()
		if !ok {
			_ = syscall.Unlinkat(parent, tmp)
		}
	}()
	if _, err = file.Write(data); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if _, err = existingRegularFileMode(parent, name); err != nil {
		return err
	}
	if err = syscall.Renameat(parent, tmp, parent, name); err != nil {
		return err
	}
	if err = syscall.Fsync(parent); err != nil {
		return err
	}
	ok = true
	return nil
}

type FindOptions struct {
	Pattern    string
	Type       string
	Hidden     bool
	MaxResults int
	MaxDepth   *int
	Matcher    *regexp.Regexp
}

func Find(ctx context.Context, path string, options FindOptions) ([]string, bool, error) {
	parent, name, err := openParent(path, false)
	if err != nil {
		return nil, false, err
	}
	defer syscall.Close(parent)
	fd, err := syscall.Openat(parent, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false, err
	}
	root := os.NewFile(uintptr(fd), path)
	defer root.Close()
	info, err := root.Stat()
	if err != nil {
		return nil, false, err
	}
	if info.Mode().IsRegular() {
		if options.Type == "directory" {
			return []string{}, false, nil
		}
		if options.Matcher == nil || options.Matcher.MatchString(filepath.Base(path)) || options.Matcher.MatchString(path) {
			return []string{path}, options.MaxResults <= 1, nil
		}
		return []string{}, false, nil
	}
	if !info.IsDir() {
		return nil, false, fmt.Errorf("path is not a regular file or directory: %s", path)
	}
	results := make([]string, 0)
	truncated := false
	var walk func(*os.File, string, int) error
	walk = func(dir *os.File, display string, depth int) error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("Search aborted: %w", err)
		}
		if options.MaxDepth != nil && depth >= *options.MaxDepth {
			return nil
		}
		entries, readErr := dir.ReadDir(-1)
		if readErr != nil {
			return readErr
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("Search aborted: %w", err)
			}
			if !options.Hidden && strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			childFD, childErr := syscall.Openat(int(dir.Fd()), entry.Name(), syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
			isDir := childErr == nil
			var childInfo os.FileInfo
			if isDir {
				child := os.NewFile(uintptr(childFD), entry.Name())
				childInfo, childErr = child.Stat()
				if childErr != nil {
					child.Close()
					return childErr
				}
				if childInfo.IsDir() {
					if options.Type != "file" && match(options.Matcher, entry.Name(), filepath.Join(display, entry.Name()), path) {
						results = append(results, filepath.Join(display, entry.Name()))
					}
					if len(results) >= options.MaxResults {
						truncated = true
						child.Close()
						return nil
					}
					if err := walk(child, filepath.Join(display, entry.Name()), depth+1); err != nil {
						child.Close()
						return err
					}
					child.Close()
					continue
				}
				child.Close()
			}
			fileFD, fileErr := syscall.Openat(int(dir.Fd()), entry.Name(), syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
			if fileErr != nil {
				continue
			} // Includes symlinks, which are never traversed.
			child := os.NewFile(uintptr(fileFD), entry.Name())
			childInfo, fileErr = child.Stat()
			child.Close()
			if fileErr != nil || !childInfo.Mode().IsRegular() {
				continue
			}
			if options.Type != "directory" && match(options.Matcher, entry.Name(), filepath.Join(display, entry.Name()), path) {
				results = append(results, filepath.Join(display, entry.Name()))
				if len(results) >= options.MaxResults {
					truncated = true
					return nil
				}
			}
		}
		return nil
	}
	if err := walk(root, path, 0); err != nil {
		return nil, false, err
	}
	return results, truncated, nil
}

func match(pattern *regexp.Regexp, name, full, root string) bool {
	if pattern == nil {
		return true
	}
	relative, err := filepath.Rel(root, full)
	return pattern.MatchString(name) || (err == nil && pattern.MatchString(relative))
}
