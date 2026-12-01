// Package storage is the S3 client for MinIO (architecture §14). Key convention:
// projects/{code}/{01_brief|02_assets|03_build|04_exports|05_delivery}/{file}.
package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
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

// ForBucket returns a client for another bucket with the same endpoints and credentials.
func (c *Client) ForBucket(bucket string) *Client {
	cp := *c
	cp.Bucket = bucket
	return &cp
}

// PresignPut signs a single PUT of exactly size bytes (Content-Length is a signed header), for browser uploads.
func (c *Client) PresignPut(ctx context.Context, key string, size int64, contentType string) (string, error) {
	r, err := c.Presign.PresignPutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(c.Bucket), Key: aws.String(key),
		ContentLength: aws.Int64(size), ContentType: aws.String(contentType)}, s3.WithPresignExpires(c.TTL))
	if err != nil {
		return "", err
	}
	return r.URL, nil
}

// Open streams an object; ErrNoObject when it does not exist.
func (c *Client) Open(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	out, err := c.S3.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(c.Bucket), Key: aws.String(key)})
	if err != nil {
		var nk *types.NoSuchKey
		if errors.As(err, &nk) {
			return nil, 0, ErrNoObject
		}
		return nil, 0, err
	}
	return out.Body, aws.ToInt64(out.ContentLength), nil
}

func (c *Client) Delete(ctx context.Context, key string) error {
	_, err := c.S3.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(c.Bucket), Key: aws.String(key)})
	return err
}

var ErrNoObject = errors.New("object not found")

// Multipart upload for big files sent straight from the agent (architecture §14: presigned PUT + multipart > 5 MB).
func (c *Client) CreateMultipart(ctx context.Context, key, contentType string) (string, error) {
	out, err := c.S3.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String(c.Bucket), Key: aws.String(key), ContentType: aws.String(contentType)})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.UploadId), nil
}

func (c *Client) PresignPart(ctx context.Context, key, uploadID string, part int32) (string, error) {
	r, err := c.Presign.PresignUploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String(c.Bucket), Key: aws.String(key), UploadId: aws.String(uploadID),
		PartNumber: aws.Int32(part)}, s3.WithPresignExpires(c.TTL))
	if err != nil {
		return "", err
	}
	return r.URL, nil
}

type Part struct {
	Number int32
	ETag   string
}

func (c *Client) CompleteMultipart(ctx context.Context, key, uploadID string, parts []Part) error {
	cp := make([]types.CompletedPart, len(parts))
	for i, p := range parts {
		cp[i] = types.CompletedPart{PartNumber: aws.Int32(p.Number), ETag: aws.String(p.ETag)}
	}
	_, err := c.S3.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String(c.Bucket), Key: aws.String(key), UploadId: aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: cp}})
	return err
}

func (c *Client) AbortMultipart(ctx context.Context, key, uploadID string) error {
	_, err := c.S3.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String(c.Bucket), Key: aws.String(key), UploadId: aws.String(uploadID)})
	return err
}

// PresignDownload signs a GET valid for ttl that makes the browser save the file under fileName.
func (c *Client) PresignDownload(ctx context.Context, key, fileName string, ttl time.Duration) (string, error) {
	r, err := c.Presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(c.Bucket), Key: aws.String(key),
		ResponseContentDisposition: aws.String(`attachment; filename="` + fileName + `"`)}, s3.WithPresignExpires(ttl))
	if err != nil {
		return "", err
	}
	return r.URL, nil
}

// PresignGet returns a time-limited download link signed for the public endpoint.
func (c *Client) PresignGet(ctx context.Context, key string) (string, error) {
	r, err := c.Presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(c.Bucket), Key: aws.String(key)}, s3.WithPresignExpires(c.TTL))
	if err != nil {
		return "", err
	}
	return r.URL, nil
}
