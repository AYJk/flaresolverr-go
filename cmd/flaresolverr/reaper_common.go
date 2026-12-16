package main

import (
	"bytes"
	"strconv"
)

// parseZombieStat extracts pid, ppid, pgid, and whether the process is in
// zombie ('Z') state from one /proc/<pid>/stat line.
func parseZombieStat(data []byte) (pid int, ppid int, pgid int, isZombie bool, ok bool) {
	openIdx := bytes.IndexByte(data, '(')
	closeIdx := bytes.LastIndexByte(data, ')')
	if openIdx < 0 || closeIdx < openIdx {
		return 0, 0, 0, false, false
	}

	parsedPID, err := strconv.Atoi(string(bytes.TrimSpace(data[:openIdx])))
	if err != nil || parsedPID <= 0 {
		return 0, 0, 0, false, false
	}

	// Fields after ')': state(0), ppid(1), pgrp(2), ...
	rest := bytes.Fields(data[closeIdx+1:])
	if len(rest) < 3 {
		return 0, 0, 0, false, false
	}

	parsedPPID, err := strconv.Atoi(string(rest[1]))
	if err != nil {
		return 0, 0, 0, false, false
	}

	parsedPGID, err := strconv.Atoi(string(rest[2]))
	if err != nil {
		return 0, 0, 0, false, false
	}

	state := rest[0]
	return parsedPID, parsedPPID, parsedPGID, len(state) == 1 && state[0] == 'Z', true
}
