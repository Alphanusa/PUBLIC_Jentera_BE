package common

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func TestNewS3WithoutEndpointDisablesUploads(t *testing.T) {
	saved := ENV
	t.Cleanup(func() { ENV = saved })

	ENV.S3_ENDPOINT = ""
	if NewS3() != nil {
		t.Error("S3_ENDPOINT is empty: NewS3() should return nil")
	}
}

// NewS3 takes the endpoint, path style, region, and keys from S3_*, and signs
// presigned URLs for S3_PUBLIC_ENDPOINT when it is set.
func TestNewS3BuildsClientsFromTheEnv(t *testing.T) {
	saved := ENV
	t.Cleanup(func() { ENV = saved })

	for _, tc := range []struct {
		public    string
		pathStyle bool
		wantURL   string // the presigned GET without its query
	}{
		{"", true, "http://rustfs:9000/uploads/a.txt"},
		{"http://localhost:9000", true, "http://localhost:9000/uploads/a.txt"},
		{"", false, "http://uploads.rustfs:9000/a.txt"},
	} {
		ENV.S3_ENDPOINT = "http://rustfs:9000"
		ENV.S3_PUBLIC_ENDPOINT = tc.public
		ENV.S3_REGION = "eu-central-1"
		ENV.S3_ACCESS_KEY, ENV.S3_SECRET_KEY = "access-key", "secret-key"
		ENV.S3_USE_PATH_STYLE = tc.pathStyle

		storage := NewS3()
		opts := storage.Client.Options()
		if got := aws.ToString(opts.BaseEndpoint); got != "http://rustfs:9000" {
			t.Errorf("S3_PUBLIC_ENDPOINT=%q: API client endpoint = %s, want S3_ENDPOINT", tc.public, got)
		}
		if opts.UsePathStyle != tc.pathStyle || opts.Region != "eu-central-1" {
			t.Errorf("API client path style = %v and region = %s, want %v and eu-central-1", opts.UsePathStyle, opts.Region, tc.pathStyle)
		}
		creds, err := opts.Credentials.Retrieve(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if creds.AccessKeyID != "access-key" || creds.SecretAccessKey != "secret-key" {
			t.Error("API client credentials are not S3_ACCESS_KEY and S3_SECRET_KEY")
		}
		if opts.RequestChecksumCalculation != aws.RequestChecksumCalculationWhenSupported ||
			opts.ResponseChecksumValidation != aws.ResponseChecksumValidationWhenSupported {
			t.Error("API client checksums are not the AWS defaults (when supported)")
		}

		req, err := storage.Presign.PresignGetObject(context.Background(), &s3.GetObjectInput{
			Bucket: aws.String("uploads"),
			Key:    aws.String("a.txt"),
		})
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(req.URL)
		if err != nil {
			t.Fatal(err)
		}
		if got := u.Scheme + "://" + u.Host + u.Path; got != tc.wantURL {
			t.Errorf("S3_PUBLIC_ENDPOINT=%q, S3_USE_PATH_STYLE=%v: presigned URL %s, want %s", tc.public, tc.pathStyle, got, tc.wantURL)
		}
		// The signature is scoped to the access key and the region.
		if cred := u.Query().Get("X-Amz-Credential"); !strings.HasPrefix(cred, "access-key/") || !strings.Contains(cred, "/eu-central-1/s3/") {
			t.Errorf("presigned URL credential scope %q, want access-key/<date>/eu-central-1/s3/...", cred)
		}
	}
}
