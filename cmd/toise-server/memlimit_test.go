package main

import (
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"testing"
)

func fakeMemEnv(goos string, files map[string]string, envVars map[string]string) memEnv {
	return memEnv{
		getenv: func(key string) string { return envVars[key] },
		readFile: func(path string) ([]byte, error) {
			if content, ok := files[path]; ok {
				return []byte(content), nil
			}
			return nil, os.ErrNotExist
		},
		goos: goos,
	}
}

func TestDefaultMemoryLimit(t *testing.T) {
	tests := []struct {
		name       string
		goos       string
		envVars    map[string]string
		files      map[string]string
		wantLimit  int64
		wantSource string
	}{
		{
			name:    "gomemlimit off wins over cgroup",
			goos:    "linux",
			envVars: map[string]string{"GOMEMLIMIT": "off"},
			files: map[string]string{
				"/sys/fs/cgroup/memory.max": "1000000\n",
			},
			wantLimit:  0,
			wantSource: "GOMEMLIMIT",
		},
		{
			name:    "gomemlimit value wins",
			goos:    "linux",
			envVars: map[string]string{"GOMEMLIMIT": "4GiB"},
			files: map[string]string{
				"/sys/fs/cgroup/memory.max": "1000000\n",
			},
			wantLimit:  0,
			wantSource: "GOMEMLIMIT",
		},
		{
			name: "non-linux is skipped even with cgroup files",
			goos: "darwin",
			files: map[string]string{
				"/sys/fs/cgroup/memory.max": "1000000\n",
			},
			wantLimit:  0,
			wantSource: "",
		},
		{
			name: "cgroup v2 number",
			goos: "linux",
			files: map[string]string{
				"/sys/fs/cgroup/memory.max": "1000000\n",
			},
			wantLimit:  900000,
			wantSource: "cgroup v2",
		},
		{
			name: "cgroup v2 max falls through to v1",
			goos: "linux",
			files: map[string]string{
				"/sys/fs/cgroup/memory.max":                   "max\n",
				"/sys/fs/cgroup/memory/memory.limit_in_bytes": "2000000\n",
			},
			wantLimit:  1800000,
			wantSource: "cgroup v1",
		},
		{
			name: "cgroup v1 unlimited falls through to meminfo",
			goos: "linux",
			files: map[string]string{
				"/sys/fs/cgroup/memory.max":                   "max\n",
				"/sys/fs/cgroup/memory/memory.limit_in_bytes": "4611686018427387904\n",
				"/proc/meminfo":                               "MemTotal: 1000000 kB\n",
			},
			wantLimit:  1000000 * 1024 / 10 * 9,
			wantSource: "host memory",
		},
		{
			name: "meminfo parsing with preceding lines and spacing",
			goos: "linux",
			files: map[string]string{
				"/proc/meminfo": "MemFree:          123456 kB\nMemAvailable:    234567 kB\nMemTotal:       16000000 kB\nSwapTotal:             0 kB\n",
			},
			wantLimit:  16000000 * 1024 / 10 * 9,
			wantSource: "host memory",
		},
		{
			name: "garbage everywhere",
			goos: "linux",
			files: map[string]string{
				"/sys/fs/cgroup/memory.max":                   "not-a-number\n",
				"/sys/fs/cgroup/memory/memory.limit_in_bytes": "-5\n",
				"/proc/meminfo":                               "MemTotal: lots kB\n",
			},
			wantLimit:  0,
			wantSource: "",
		},
		{
			name:       "missing files",
			goos:       "linux",
			files:      map[string]string{},
			wantLimit:  0,
			wantSource: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := fakeMemEnv(tt.goos, tt.files, tt.envVars)
			limit, source := defaultMemoryLimit(env)
			if limit != tt.wantLimit {
				t.Errorf("limit = %d, want %d", limit, tt.wantLimit)
			}
			if source != tt.wantSource {
				t.Errorf("source = %q, want %q", source, tt.wantSource)
			}
		})
	}
}

func TestApplyDefaultMemoryLimitLeavesGOMEMLIMITAlone(t *testing.T) {
	before := debug.SetMemoryLimit(-1)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	env := fakeMemEnv("linux", map[string]string{"/sys/fs/cgroup/memory.max": "1000000\n"}, map[string]string{"GOMEMLIMIT": "off"})

	applyDefaultMemoryLimit(env, logger)

	after := debug.SetMemoryLimit(-1)
	if after != before {
		t.Errorf("memory limit changed: before = %d, after = %d", before, after)
	}
}
