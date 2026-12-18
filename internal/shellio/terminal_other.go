//go:build !unix

package shellio

func terminalKeyReady(int) bool { return false }
