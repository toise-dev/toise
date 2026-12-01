package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestAnnotationsPrefixDefaultsEmpty pins that the annotations prefix defaults to empty.
func TestAnnotationsPrefixDefaultsEmpty(t *testing.T) {
	if got := Default().LogShipS3AnnotationsPrefix; got != "" {
		t.Fatalf("default LogShipS3AnnotationsPrefix = %q, want empty", got)
	}
}

// TestAnnotationsPrefixFromEnv pins that the annotations prefix is read from the environment.
func TestAnnotationsPrefixFromEnv(t *testing.T) {
	c, err := Load(nil, env(map[string]string{
		"TOISE_LOG_SHIPPING_S3_ANNOTATIONS_PREFIX": "shared",
		"TOISE_LOG_SHIPPING_S3_BUCKET":             "b",
		"TOISE_LOG_SHIPPING_S3_ENDPOINT":           "s3.example.com",
		"TOISE_LOG_SHIPPING_INTERVAL":              "30s",
	}))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.LogShipS3AnnotationsPrefix != "shared" {
		t.Fatalf("LogShipS3AnnotationsPrefix = %q, want %q", c.LogShipS3AnnotationsPrefix, "shared")
	}
}

// TestAnnotationsPrefixFromYAML pins that the annotations prefix is read from a YAML config file.
func TestAnnotationsPrefixFromYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("log_shipping_s3_annotations_prefix: shared\nlog_shipping_s3_bucket: b\nlog_shipping_s3_endpoint: s3.example.com\nlog_shipping_interval: 30s\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	c, err := Load([]string{"--config", path}, env(nil))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.LogShipS3AnnotationsPrefix != "shared" {
		t.Fatalf("LogShipS3AnnotationsPrefix = %q, want %q", c.LogShipS3AnnotationsPrefix, "shared")
	}
}

// TestAnnotationsPrefixNeedsS3Bucket pins that setting the annotations prefix without an S3 bucket fails validation.
func TestAnnotationsPrefixNeedsS3Bucket(t *testing.T) {
	c := Default()
	c.LogShipS3AnnotationsPrefix = "shared"
	err := c.Validate()
	if err == nil {
		t.Fatal("Validate: want error, got nil")
	}
	if !strings.Contains(err.Error(), "log_shipping_s3_annotations_prefix") {
		t.Fatalf("error %q does not mention log_shipping_s3_annotations_prefix", err)
	}
	c.LogShipS3Bucket = "b"
	c.LogShipS3Endpoint = "s3.example.com"
	c.LogShipInterval = Duration(30 * time.Second)
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}
