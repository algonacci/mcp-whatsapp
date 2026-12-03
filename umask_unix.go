//go:build unix

package main

import "syscall"

// tightenUmask makes all files created by this process private to the owner:
// the store contains WhatsApp session keys and message history.
func tightenUmask() {
	syscall.Umask(0o077)
}
