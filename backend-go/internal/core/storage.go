package core

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// Storage is the bucket: Client for the backend's own calls (MinIO's internal endpoint locally, Amazon S3
// with the instance role in production) and Presign for URLs the browser uses (the accelerate endpoint,
// the public MinIO endpoint, or S3's regional endpoint).
type Storage struct {
	Bucket  string
	Client  *s3.Client
	Presign *s3.PresignClient
}

func NewStorage(ctx context.Context, c Config) (*Storage, error) {
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(c.S3Region)}
	if c.S3AccessKey != "" && c.S3SecretKey != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(c.S3AccessKey, c.S3SecretKey, "")))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	client := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		if c.S3Endpoint != "" {
			o.BaseEndpoint = aws.String(c.S3Endpoint)
			o.UsePathStyle = true // MinIO
		}
		// Only send/expect checksums where S3 needs them (MinIO and presigned flows stay compatible).
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
	signer := s3.NewFromConfig(awsCfg, func(o *s3.Options) {
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		switch {
		case c.S3Accelerate:
			o.UseAccelerate = true
		case c.S3PublicEndpoint != "":
			o.BaseEndpoint = aws.String(c.S3PublicEndpoint)
			o.UsePathStyle = true
		case c.S3Endpoint != "":
			o.BaseEndpoint = aws.String(c.S3Endpoint)
			o.UsePathStyle = true
		}
		// else: Amazon S3's regional virtual-hosted endpoint (bucket.s3.<region>.amazonaws.com)
	})
	return &Storage{Bucket: c.S3Bucket, Client: client, Presign: s3.NewPresignClient(signer)}, nil
}

// PresignPut is a URL for one PUT of exactly `size` bytes of `contentType` (both signed: S3 refuses others).
func (s *Storage) PresignPut(ctx context.Context, key, contentType string, size int64, expires time.Duration) (string, error) {
	req, err := s.Presign.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: &s.Bucket, Key: &key, ContentType: &contentType, ContentLength: &size},
		s3.WithPresignExpires(expires))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

// PresignPart is a URL for one part of a multipart upload.
func (s *Storage) PresignPart(ctx context.Context, key, uploadID string, part int32, expires time.Duration) (string, error) {
	req, err := s.Presign.PresignUploadPart(ctx, &s3.UploadPartInput{Bucket: &s.Bucket, Key: &key, UploadId: &uploadID, PartNumber: &part},
		s3.WithPresignExpires(expires))
	if err != nil {
		return "", err
	}
	return req.URL, nil
}

func (s *Storage) CreateMultipart(ctx context.Context, key, contentType string) (string, error) {
	out, err := s.Client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &s.Bucket, Key: &key, ContentType: &contentType})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.UploadId), nil
}

type Part struct {
	Number int32
	ETag   string
}

func (s *Storage) CompleteMultipart(ctx context.Context, key, uploadID string, parts []Part) error {
	done := make([]types.CompletedPart, len(parts))
	for i, p := range parts {
		done[i] = types.CompletedPart{PartNumber: aws.Int32(p.Number), ETag: aws.String(p.ETag)}
	}
	_, err := s.Client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: &s.Bucket, Key: &key, UploadId: &uploadID,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: done}})
	return err
}

func (s *Storage) AbortMultipart(ctx context.Context, key, uploadID string) error {
	_, err := s.Client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: &s.Bucket, Key: &key, UploadId: &uploadID})
	return err
}

// Head reads the first bytes of an object: (first bytes, total size from Content-Range).
func (s *Storage) Head(ctx context.Context, key string, n int) ([]byte, int64, error) {
	rng := "bytes=0-" + itoa(int64(n-1))
	out, err := s.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: &s.Bucket, Key: &key, Range: &rng})
	if err != nil {
		return nil, 0, err
	}
	defer out.Body.Close()
	data, err := io.ReadAll(out.Body)
	if err != nil {
		return nil, 0, err
	}
	total := int64(0)
	if cr := aws.ToString(out.ContentRange); cr != "" {
		if i := strings.LastIndex(cr, "/"); i >= 0 {
			total, _ = parseInt64(cr[i+1:])
		}
	}
	return data, total, nil
}

// Get is an object (or a byte range of it, e.g. "bytes=0-1023").
func (s *Storage) Get(ctx context.Context, key, byteRange string) (*s3.GetObjectOutput, error) {
	in := &s3.GetObjectInput{Bucket: &s.Bucket, Key: &key}
	if byteRange != "" {
		in.Range = &byteRange
	}
	return s.Client.GetObject(ctx, in)
}

func (s *Storage) Put(ctx context.Context, key, contentType string, data []byte) error {
	_, err := s.Client.PutObject(ctx, &s3.PutObjectInput{Bucket: &s.Bucket, Key: &key, ContentType: &contentType, Body: bytes.NewReader(data), ContentLength: aws.Int64(int64(len(data)))})
	return err
}

func (s *Storage) Delete(ctx context.Context, key string) error {
	_, err := s.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &s.Bucket, Key: &key})
	return err
}

func (s *Storage) Copy(ctx context.Context, from, to string) error {
	source := s.Bucket + "/" + from
	_, err := s.Client.CopyObject(ctx, &s3.CopyObjectInput{Bucket: &s.Bucket, Key: &to, CopySource: &source})
	return err
}

// ErrorCode is an S3 error's code ("NoSuchKey", "InvalidRange", ...), or "".
func ErrorCode(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode()
	}
	return ""
}

func parseInt64(s string) (int64, error) {
	var n int64
	for _, ch := range strings.TrimSpace(s) {
		if ch < '0' || ch > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int64(ch-'0')
	}
	return n, nil
}
