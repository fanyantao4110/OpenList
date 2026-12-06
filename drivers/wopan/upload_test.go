package template

import (
	"bytes"
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
)

// uploadPart keeps what the driver declared in one upload2C request.
type uploadPart struct {
	partIndex string
	partSize  string
	totalPart string
	fileBytes int
}

// uploadTransport answers the multipart upload2C endpoint, which the dispatcher
// mock does not know about, and forwards everything else to it.
func uploadTransport(t *testing.T, base http.RoundTripper, parts *[]uploadPart) http.RoundTripper {
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			return base.RoundTrip(r)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read upload2C body: %v", err)
		}
		part, err := readUploadPart(bytes.NewReader(raw), r.Header.Get("Content-Type"))
		if err != nil {
			t.Fatalf("decode upload2C body: %v", err)
		}
		*parts = append(*parts, part)
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Body: io.NopCloser(strings.NewReader(
				`{"code":"0000","data":{"fid":"test-fid"},"msg":""}`)),
			Header:  http.Header{"Content-Type": []string{"application/json;charset=UTF-8"}},
			Request: r,
		}, nil
	})
}

func readUploadPart(r io.Reader, contentType string) (uploadPart, error) {
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return uploadPart{}, err
	}
	part := uploadPart{}
	mr := multipart.NewReader(r, params["boundary"])
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return part, nil
		}
		if err != nil {
			return part, err
		}
		data, err := io.ReadAll(p)
		if err != nil {
			return part, err
		}
		switch p.FormName() {
		case "partIndex":
			part.partIndex = string(data)
		case "partSize":
			part.partSize = string(data)
		case "totalPart":
			part.totalPart = string(data)
		case "file":
			part.fileBytes = len(data)
		}
	}
}

func newTestStream(size int64, content string) *stream.FileStream {
	return &stream.FileStream{
		Obj:      &model.Object{ID: "0", Name: "test.bin", Size: size},
		Reader:   strings.NewReader(content),
		Mimetype: "application/octet-stream",
	}
}

// upload2C answers 400 Bad Request whenever fileSize is not positive, and the
// service cannot store an empty file at all. Windows still sends a zero-length
// PUT to create a file before sending its content, so forwarding that
// placeholder turns into an HTTP 500 on WebDAV and the client retries until it
// looks frozen.
func TestPutSizeGuard(t *testing.T) {
	tests := []struct {
		name        string
		size        int64
		content     string
		wantErr     bool
		wantUploads int
	}{
		{name: "empty stream is skipped", size: 0},
		{name: "unknown size is rejected", size: -1, wantErr: true},
		{name: "content is uploaded", size: 10, content: "0123456789", wantUploads: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := &woPanMock{}
			var uploads []uploadPart
			d := &Wopan{Addition: Addition{
				AccessToken:  "0123456789abcdef",
				RefreshToken: "refresh",
			}}
			newTestClient(d, uploadTransport(t, mock.transport(t), &uploads))
			if err := d.initClient(context.Background()); err != nil {
				t.Fatalf("initClient returned error: %v", err)
			}
			calls := len(mock.calls)

			progress := -1.0
			err := d.Put(context.Background(), &model.Object{ID: "0", IsFolder: true},
				newTestStream(tt.size, tt.content), func(p float64) { progress = p })
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error, got nil")
				}
			} else if err != nil {
				t.Fatalf("Put returned error: %v", err)
			}
			if len(uploads) != tt.wantUploads {
				t.Fatalf("upload2C requests = %d, want %d", len(uploads), tt.wantUploads)
			}
			if tt.wantUploads == 0 {
				if len(mock.calls) != calls {
					t.Fatalf("a rejected upload still reached the API: calls %v", mock.calls[calls:])
				}
				return
			}
			got := uploads[0]
			if got.fileBytes != 10 || got.partIndex != "1" || got.totalPart != "1" || got.partSize != "10" {
				t.Fatalf("upload2C part = %+v", got)
			}
			if progress != 100 {
				t.Fatalf("progress = %v, want 100", progress)
			}
		})
	}
}
