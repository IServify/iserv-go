package iserv

import (
	"context"
	"io"

	"github.com/IServify/iserv-go/internal/dav"
	"github.com/IServify/iserv-go/internal/session"
)

// FilesService accesses user and group files via IServ WebDAV.
type FilesService struct {
	client *Client
}

// List returns the sorted files and subdirectories at dirPath (defaults to "/").
// Directory traversal segments ("..") and null bytes are rejected with [ErrValidation].
func (s *FilesService) List(ctx context.Context, dirPath string) ([]FileEntry, error) {
	clean, err := dav.SanitizePath(dirPath, true)
	if err != nil {
		return nil, mapInternalError("files.list", err)
	}

	var out []FileEntry
	err = s.client.do(ctx, "files.list", func(sess *session.Session) error {
		entries, listErr := dav.ListWebDAV(ctx, sess, clean)
		if listErr != nil {
			return listErr
		}
		out = make([]FileEntry, 0, len(entries))
		for _, e := range entries {
			out = append(out, FileEntry{
				Name:        e.Name,
				Path:        e.Path,
				IsDir:       e.IsDir,
				Size:        e.Size,
				ContentType: e.ContentType,
				ModifiedAt:  e.ModifiedAt,
				ETag:        e.ETag,
			})
		}
		return nil
	})
	return out, err
}

// Download opens a live stream for downloading the file at filePath.
// Callers must close the returned [FileDownload.Body] when finished.
func (s *FilesService) Download(ctx context.Context, filePath string) (*FileDownload, error) {
	clean, err := dav.SanitizePath(filePath, false)
	if err != nil {
		return nil, mapInternalError("files.download", err)
	}

	var out *FileDownload
	err = s.client.do(ctx, "files.download", func(sess *session.Session) error {
		body, ct, size, fileName, dlErr := dav.DownloadWebDAV(ctx, sess, clean)
		if dlErr != nil {
			return dlErr
		}
		out = &FileDownload{
			Body:        body,
			FileName:    fileName,
			ContentType: ct,
			Size:        size,
		}
		return nil
	})
	return out, err
}

// DownloadTo streams the remote file at filePath directly into w without
// buffering the entire file in memory, returning the number of bytes written.
func (s *FilesService) DownloadTo(ctx context.Context, filePath string, w io.Writer) (int64, error) {
	if w == nil {
		return 0, newValidationError("files.download_to", "nil_writer", "destination writer must not be nil", "w")
	}
	dl, err := s.Download(ctx, filePath)
	if err != nil {
		return 0, err
	}
	n, copyErr := io.Copy(w, dl.Body)
	closeErr := dl.Body.Close()
	if copyErr != nil {
		return n, wrapError(ErrUpstreamProtocol, "files.download_to", "stream_copy_failed", "failed streaming file download", copyErr)
	}
	if closeErr != nil {
		return n, wrapError(ErrUpstreamProtocol, "files.download_to", "stream_close_failed", "failed closing download stream", closeErr)
	}
	return n, nil
}
