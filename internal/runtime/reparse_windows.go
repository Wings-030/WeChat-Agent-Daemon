package runtime

import (
	"path/filepath"
	"syscall"
)

// Junctions may be left intact by EvalSymlinks. Refuse remaining reparse
// points at any level of a public media path, including the sandbox root.
func hasReparsePoint(path string) bool {
	for {
		p, err := syscall.UTF16PtrFromString(path)
		if err != nil {
			return true
		}
		attrs, err := syscall.GetFileAttributes(p)
		if err == nil && attrs&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return true
		}
		if err != nil && err != syscall.ERROR_FILE_NOT_FOUND && err != syscall.ERROR_PATH_NOT_FOUND {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}
