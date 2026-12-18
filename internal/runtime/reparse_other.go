//go:build !windows

package runtime

func hasReparsePoint(string) bool { return false }
