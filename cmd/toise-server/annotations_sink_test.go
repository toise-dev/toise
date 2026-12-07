package main

import (
	"testing"

	"github.com/toise-dev/toise/internal/config"
	"github.com/toise-dev/toise/internal/logship"
)

// TestAnnotationS3Config pins that the annotations S3 config is derived from the segment S3 settings with its own prefix.
func TestAnnotationS3Config(t *testing.T) {
	base := func(mutate func(*config.Config)) config.Config {
		c := config.Default()
		c.LogShipS3Prefix = "replica-b"
		c.LogShipS3Endpoint = "s3.example.com:9000"
		c.LogShipS3Bucket = "toise-segments"
		c.LogShipS3Region = "eu-west"
		c.LogShipS3AccessKey = "ak"
		c.LogShipS3SecretKey = "sk"
		c.LogShipS3UseSSL = true
		mutate(&c)
		return c
	}

	tests := []struct {
		name string
		cfg  config.Config
		ok   bool
		want logship.S3Config
	}{
		{
			name: "no annotations prefix with S3 configured",
			cfg: base(func(c *config.Config) {
				c.LogShipS3AnnotationsPrefix = ""
			}),
			ok: false,
		},
		{
			name: "annotations prefix set but no bucket",
			cfg: base(func(c *config.Config) {
				c.LogShipS3Bucket = ""
				c.LogShipS3AnnotationsPrefix = "shared"
				c.LogShipDir = "/var/lib/toise/ship"
			}),
			ok: false,
		},
		{
			name: "both set",
			cfg: base(func(c *config.Config) {
				c.LogShipS3AnnotationsPrefix = "shared"
			}),
			ok: true,
			want: logship.S3Config{
				Endpoint:  "s3.example.com:9000",
				Bucket:    "toise-segments",
				Region:    "eu-west",
				AccessKey: "ak",
				SecretKey: "sk",
				UseSSL:    true,
				Prefix:    "shared",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := annotationS3Config(tc.cfg)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if !tc.ok {
				return
			}
			if got != tc.want {
				t.Fatalf("S3Config = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestAnnotationSyncTarget pins that annotations leave the segment sink only when their own prefix is set.
func TestAnnotationSyncTarget(t *testing.T) {
	c := config.Default()
	c.LogShipS3Endpoint = "s3.example.com:9000"
	c.LogShipS3Bucket = "toise-segments"
	c.LogShipS3Prefix = "replica-b"
	c.LogShipS3AccessKey = "ak"
	c.LogShipS3SecretKey = "sk"
	segments, err := logship.NewS3Sink(logship.S3Config{Endpoint: c.LogShipS3Endpoint, Bucket: c.LogShipS3Bucket, Prefix: c.LogShipS3Prefix, AccessKey: "ak", SecretKey: "sk"})
	if err != nil {
		t.Fatalf("NewS3Sink: %v", err)
	}

	got, err := annotationSyncTarget(c, segments)
	if err != nil {
		t.Fatalf("annotationSyncTarget without prefix: %v", err)
	}
	if got != logship.Sink(segments) {
		t.Fatal("without an annotations prefix, annotations must sync through the segment sink")
	}

	c.LogShipS3AnnotationsPrefix = "shared"
	got, err = annotationSyncTarget(c, segments)
	if err != nil {
		t.Fatalf("annotationSyncTarget with prefix: %v", err)
	}
	if got == logship.Sink(segments) {
		t.Fatal("with an annotations prefix, annotations must not sync through the segment sink")
	}
}
