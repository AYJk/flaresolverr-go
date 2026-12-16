package main

import "testing"

func TestParseZombieStat(t *testing.T) {
	tests := []struct {
		name       string
		line       string
		wantPID    int
		wantPPID   int
		wantPGID   int
		wantZombie bool
		wantOK     bool
	}{
		{
			name:       "reparented zombie renderer",
			line:       "14823 (chromium) Z 1 14800 14800 0 -1 4194560 120 0 0 0 5 2 0 0 20 0 1 0 12345 0 0",
			wantPID:    14823,
			wantPPID:   1,
			wantPGID:   14800,
			wantZombie: true,
			wantOK:     true,
		},
		{
			name:       "command with spaces and parens",
			line:       "902 (chrome (type=renderer)) S 850 850 850 0 -1 0 0 0 0 0 1 1 0 0 20 0 4 0 99 1024 64",
			wantPID:    902,
			wantPPID:   850,
			wantPGID:   850,
			wantZombie: false,
			wantOK:     true,
		},
		{
			name:   "malformed line",
			line:   "broken stat line",
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pid, ppid, pgid, zombie, ok := parseZombieStat([]byte(tt.line))
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if pid != tt.wantPID || ppid != tt.wantPPID || pgid != tt.wantPGID || zombie != tt.wantZombie {
				t.Errorf("got (pid=%d, ppid=%d, pgid=%d, zombie=%v), want (%d, %d, %d, %v)",
					pid, ppid, pgid, zombie, tt.wantPID, tt.wantPPID, tt.wantPGID, tt.wantZombie)
			}
		})
	}
}
