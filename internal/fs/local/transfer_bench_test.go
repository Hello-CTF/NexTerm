package local

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/fs/chunked"
)

const benchLatency = 50 * time.Millisecond

// BenchmarkSmallFiles moves 40 files of 4 KiB over a link with a 50 ms round trip, one at a time and four at a time
// as the transfer queue does.
func BenchmarkSmallFiles(b *testing.B) {
	for _, direction := range []string{"upload", "download"} {
		for _, parallel := range []int{1, 4} {
			b.Run(fmt.Sprintf("%s/parallel=%d", direction, parallel), func(b *testing.B) {
				filesystem, _, root := newLatencySFTP(b, benchLatency)
				local := b.TempDir()
				const files = 40
				from := local
				if direction == "download" {
					from = root
				}
				for i := range files {
					if err := os.WriteFile(filepath.Join(from, fmt.Sprintf("f%d", i)), randomPayload(4<<10, int64(i)), 0o600); err != nil {
						b.Fatal(err)
					}
				}
				b.ResetTimer()
				for round := range b.N {
					jobs := make(chan int)
					var group sync.WaitGroup
					for range parallel {
						group.Add(1)
						go func() {
							defer group.Done()
							for i := range jobs {
								name := fmt.Sprintf("f%d", i)
								target := fmt.Sprintf("%s-%d", name, round)
								var err error
								if direction == "upload" {
									_, err = Upload(context.Background(), filepath.Join(local, name), filesystem, filepath.Join(root, target), TransferOptions{})
								} else {
									_, err = Download(context.Background(), filesystem, filepath.Join(root, name), filepath.Join(local, target), TransferOptions{})
								}
								if err != nil {
									b.Error(err)
								}
							}
						}()
					}
					for i := range files {
						jobs <- i
					}
					close(jobs)
					group.Wait()
				}
				b.ReportMetric(b.Elapsed().Seconds()*1000/float64(b.N*files), "ms/file")
			})
		}
	}
}

// BenchmarkChunkedUpload sends 16 MiB in chunks the way the page does, commit included.
func BenchmarkChunkedUpload(b *testing.B) {
	for _, chunkSize := range []int{1 << 20, 4 << 20} {
		b.Run(fmt.Sprintf("chunk=%dMiB", chunkSize>>20), func(b *testing.B) {
			filesystem, _, root := newLatencySFTP(b, benchLatency)
			payload := randomPayload(16<<20, 9)
			b.SetBytes(int64(len(payload)))
			for round := range b.N {
				upload, err := chunked.New(fmt.Sprintf("%026d", round+1), filepath.Join(root, fmt.Sprintf("c%d", round)), int64(len(payload)), chunkSize)
				if err != nil {
					b.Fatal(err)
				}
				for index := 0; index*chunkSize < len(payload); index++ {
					data := payload[index*chunkSize : min((index+1)*chunkSize, len(payload))]
					sum := sha256.Sum256(data)
					if _, err := upload.WriteChunk(context.Background(), filesystem, chunked.Chunk{Index: int64(index), Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Data: data}); err != nil {
						b.Fatal(err)
					}
				}
				if _, err := upload.Commit(context.Background(), filesystem); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
