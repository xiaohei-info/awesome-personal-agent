//go:build !apa_testclock

package client

// testBuild is false in release builds: no build lock, no build header (see build_testclock.go).
const testBuild = false

func buildLock(Env) error { return nil }

func urlLock(string) error { return nil }
