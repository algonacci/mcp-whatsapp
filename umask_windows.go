//go:build windows

package main

// tightenUmask is a no-op on Windows, which has no umask; file ACLs default to
// the creating user there.
func tightenUmask() {}
