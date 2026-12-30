package common

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/gofiber/fiber/v3/log"
)

// S3 holds the two clients the uploads module needs: Client for bucket operations
// (create/complete/abort multipart, head, delete) and Presign for the presigned URLs
// that let the browser upload and download directly from the storage.
type S3 struct {
	Client  *s3.Client
	Presign *s3.PresignClient
}

// NewS3 builds the S3 clients for any S3-compatible storage (AWS S3, RustFS, ...):
// custom endpoint, optional path-style addressing, and an optional public endpoint
// (S3_PUBLIC_ENDPOINT) for presigned URLs. It returns nil when S3_ENDPOINT is
// empty: uploads are then disabled.
//
// Everything comes from S3_*; the AWS_* variables and ~/.aws files are not read.
func NewS3() *S3 {
	if ENV.S3_ENDPOINT == "" {
		log.Info("S3_ENDPOINT not set, skipping S3 initialization (uploads disabled)")
		return nil
	}

	clientFor := func(endpoint string) *s3.Client {
		return s3.New(s3.Options{
			Region:       ENV.S3_REGION,
			Credentials:  credentials.NewStaticCredentialsProvider(ENV.S3_ACCESS_KEY, ENV.S3_SECRET_KEY, ""),
			BaseEndpoint: aws.String(endpoint),
			UsePathStyle: ENV.S3_USE_PATH_STYLE,
			// The AWS config loader set these defaults; without them the client only
			// adds checksums where an operation requires one.
			RequestChecksumCalculation: aws.RequestChecksumCalculationWhenSupported,
			ResponseChecksumValidation: aws.ResponseChecksumValidationWhenSupported,
		})
	}
	client := clientFor(ENV.S3_ENDPOINT)
	// Presigned URLs are opened by the browser, which may reach the storage at
	// another address than the API does (docker compose: http://rustfs:9000 for the
	// API, http://localhost:9000 for the browser). The signature covers the host,
	// so the URL must be signed for the address the browser uses.
	presign := client
	if ENV.S3_PUBLIC_ENDPOINT != "" {
		presign = clientFor(ENV.S3_PUBLIC_ENDPOINT)
	}
	log.Info("S3 client initialized")
	return &S3{Client: client, Presign: s3.NewPresignClient(presign)}
}
