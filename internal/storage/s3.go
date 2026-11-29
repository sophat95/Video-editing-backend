// Package storage is the S3 client for MinIO (architecture §14). Key convention:
// projects/{code}/{01_brief|02_assets|03_build|04_exports|05_delivery}/{file}.
package storage

import (
	"bytes"
	"context"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

type Client struct {
	S3      *s3.Client
	Presign *s3.PresignClient
	Bucket  string
	TTL     time.Duration
}

type Options struct {
	Endpoint, PublicEndpoint, Region, AccessKey, SecretKey, Bucket string
	ForcePathStyle                                                 bool
	PresignTTL                                                     time.Duration
}

func newS3(endpoint string, o Options) *s3.Client {
	return s3.New(s3.Options{
		Region:       o.Region,
		BaseEndpoint: aws.String(endpoint),
		UsePathStyle: o.ForcePathStyle,
		Credentials:  credentials.NewStaticCredentialsProvider(o.AccessKey, o.SecretKey, ""),
	})
}

// New signs presigned URLs against the public endpoint, so clients outside Docker can use them.
func New(o Options) *Client {
	return &Client{
		S3:      newS3(o.Endpoint, o),
		Presign: s3.NewPresignClient(newS3(o.PublicEndpoint, o)),
		Bucket:  o.Bucket,
		TTL:     o.PresignTTL,
	}
}

func (c *Client) Ping(ctx context.Context) error {
	_, err := c.S3.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(c.Bucket)})
	return err
}

// Put stores a small object (proposal, report) under key.
func (c *Client) Put(ctx context.Context, key string, body []byte, contentType string) error {
	_, err := c.S3.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(c.Bucket), Key: aws.String(key), Body: bytes.NewReader(body),
		ContentType: aws.String(contentType), ContentLength: aws.Int64(int64(len(body)))})
	return err
}

// PresignGet returns a time-limited download link signed for the public endpoint.
func (c *Client) PresignGet(ctx context.Context, key string) (string, error) {
	r, err := c.Presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(c.Bucket), Key: aws.String(key)}, s3.WithPresignExpires(c.TTL))
	if err != nil {
		return "", err
	}
	return r.URL, nil
}
