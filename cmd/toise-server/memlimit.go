package main

import (
	"log/slog"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
)

type memEnv struct {
	getenv   func(string) string
	readFile func(string) ([]byte, error)
	goos     string
}

func defaultMemEnv() memEnv {
	return memEnv{
		getenv:   os.Getenv,
		readFile: os.ReadFile,
		goos:     runtime.GOOS,
	}
}

func defaultMemoryLimit(env memEnv) (limit int64, source string) {
	if env.getenv("GOMEMLIMIT") != "" {
		// The runtime has already applied the operator's value ("off" included);
		// overriding it here would silently discard their choice.
		return 0, "GOMEMLIMIT"
	}
	if env.goos != "linux" {
		return 0, ""
	}
	if total, ok := readPositive(env, "/sys/fs/cgroup/memory.max"); ok {
		return total / 10 * 9, "cgroup v2"
	}
	if total, ok := readPositive(env, "/sys/fs/cgroup/memory/memory.limit_in_bytes"); ok && total < 1<<60 {
		// Values of 1<<60 or larger are how cgroup v1 spells "unlimited".
		return total / 10 * 9, "cgroup v1"
	}
	if total, ok := memTotal(env); ok {
		return total / 10 * 9, "host memory"
	}
	return 0, ""
}

func readPositive(env memEnv, path string) (int64, bool) {
	data, err := env.readFile(path)
	if err != nil {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

func memTotal(env memEnv) (int64, bool) {
	data, err := env.readFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "MemTotal:" {
			continue
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || kb <= 0 || kb > math.MaxInt64/1024 {
			return 0, false
		}
		return kb * 1024, true
	}
	return 0, false
}

func applyDefaultMemoryLimit(env memEnv, logger *slog.Logger) {
	limit, source := defaultMemoryLimit(env)
	switch {
	case source == "GOMEMLIMIT":
		logger.Info("memory limit left to GOMEMLIMIT")
	case limit > 0:
		debug.SetMemoryLimit(limit)
		logger.Info("memory limit set", "bytes", limit, "source", source)
	default:
		logger.Info("no memory limit found; the runtime default applies")
	}
}
