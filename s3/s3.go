package s3

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/cooperspencer/gickup/logger"
	"github.com/cooperspencer/gickup/types"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// getCredentials returns the appropriate credentials based on the S3Repo configuration
func getCredentials(s3repo types.S3Repo) *credentials.Credentials {
	if s3repo.UseStaticCreds {
		return credentials.NewStaticV4(s3repo.AccessKey, s3repo.SecretKey, s3repo.Token)
	}
	return credentials.NewIAM("")
}

// UploadDirToS3 uploads the contents of a directory to S3-compatible storage
func UploadDirToS3(directory string, s3repo types.S3Repo, options *minio.PutObjectOptions) error {
	// Initialize minio client object.
	client, err := minio.New(s3repo.Endpoint, &minio.Options{
		Creds:  getCredentials(s3repo),
		Secure: s3repo.UseSSL,
		Region: s3repo.Region,
	})
	if err != nil {
		return err
	}
	err = filepath.Walk(directory, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || (info.Mode()&os.ModeSymlink != 0) {
			return nil // Skip directories and symbolic links
		}

		// Open the file
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()

		// Get file info
		stat, err := file.Stat()
		if err != nil {
			return err
		}

		// Upload the file to S3-compatible storage
		relPath, err := filepath.Rel(directory, path)
		if err != nil {
			return err
		}
		objectName := filepath.ToSlash(relPath) // Object name in bucket

		if options == nil {
			options = &minio.PutObjectOptions{}
		}

		_, err = client.PutObject(context.Background(), s3repo.Bucket, objectName, file, stat.Size(), *options)
		if err != nil {
			return err
		}

		return nil
	})
	if err != nil {
		return err
	}
	return nil
}

// DeleteObjectsNotInRepo deletes objects from the bucket that are not present in the repository
func DeleteObjectsNotInRepo(directory, bucketdir string, s3repo types.S3Repo) error {
	sub := logger.CreateSubLogger("stage", "s3", "endpoint", s3repo.Endpoint, "bucket", s3repo.Bucket)
	// Initialize minio client object.
	client, err := minio.New(s3repo.Endpoint, &minio.Options{
		Creds:  getCredentials(s3repo),
		Secure: s3repo.UseSSL,
		Region: s3repo.Region,
	})
	if err != nil {
		return err
	}

	// List objects in the bucket within the specified directory (prefix)
	for object := range client.ListObjects(context.Background(), s3repo.Bucket, minio.ListObjectsOptions{
		Prefix:    bucketdir + "/", // Only list objects within the specific bucket directory
		Recursive: true,
	}) {
		if object.Err != nil {
			return object.Err
		}
		stale, err := isStale(directory, object.Key)
		if err != nil {
			return err
		}
		if stale {
			sub.Debug().Msgf("Removing %s from bucket %s", object.Key, s3repo.Bucket)
			// File does not exist in the repository, delete it from the bucket
			err := client.RemoveObject(context.Background(), s3repo.Bucket, object.Key, minio.RemoveObjectOptions{})
			if err != nil {
				return err
			}
		}
	}

	return nil
}

// isStale reports whether key no longer has a matching file in directory.
func isStale(directory, key string) (bool, error) {
	info, err := os.Stat(filepath.Join(directory, key))
	if err == nil {
		// Replacing branch "a" with "a/b" turns the file into a directory.
		// A key ending in "/" is a folder marker, not an uploaded file.
		return info.IsDir() && !strings.HasSuffix(key, "/"), nil
	}
	// Replacing branch "a/b" with "a" makes the lookup fail with ENOTDIR,
	// which os.IsNotExist does not cover.
	if os.IsNotExist(err) || errors.Is(err, syscall.ENOTDIR) {
		return true, nil
	}
	return false, err
}
