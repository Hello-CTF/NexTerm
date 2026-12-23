package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/deviceproto"
	"github.com/Hello-CTF/NexTerm/internal/fs/local"
	"github.com/Hello-CTF/NexTerm/internal/transport/base"
)

// ListChunkEntries bounds one FrameListed batch so a chunk stays well under
// the frame payload cap.
const ListChunkEntries = 256

// listSignInterval is how often a listing that still advances says so; a variable so tests can shorten it.
var listSignInterval = 5 * time.Second

// Server serves filesystem operations through the local file system as the
// user it runs as: the device agent serves it per fleet bridge, and the helper
// file channel serves it per stream of one multiplexed SSH exec channel.
type Server struct {
	files *local.FileSystem
}

func NewServer() *Server {
	return &Server{files: local.New()}
}

// ServeConn serves the single operation requested on conn and closes conn
// when done. Operation failures are reported to the client as error frames;
// the returned error only covers a broken connection itself.
func (s *Server) ServeConn(ctx context.Context, conn net.Conn) error {
	defer func() { _ = conn.Close() }()
	kind, payload, err := deviceproto.ReadFrame(conn)
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	switch kind {
	case deviceproto.FrameRoots:
		roots, err := s.files.Roots(ctx)
		if err != nil {
			return deviceproto.WriteError(conn, err)
		}
		return deviceproto.WriteMessage(conn, deviceproto.FrameRootsReply, roots)
	case deviceproto.FrameList:
		return s.serveList(ctx, conn, payload)
	case deviceproto.FrameReadFile:
		return s.serveReadFile(ctx, conn, payload)
	case deviceproto.FrameReadRange:
		return s.serveReadRange(ctx, conn, payload)
	case deviceproto.FrameWriteFile:
		return s.serveWriteFile(ctx, conn, payload)
	case deviceproto.FrameCreateFile:
		return s.serveUnary(conn, payload, func(msg deviceproto.PathMsg) error {
			return s.files.CreateFile(ctx, msg.Path)
		})
	case deviceproto.FrameMkdir:
		return s.serveUnary(conn, payload, func(msg deviceproto.PathMsg) error {
			return s.files.Mkdir(ctx, msg.Path)
		})
	case deviceproto.FrameRename:
		var msg deviceproto.RenameMsg
		if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
			return deviceproto.WriteError(conn, err)
		}
		return s.finishUnary(conn, s.files.Rename(ctx, msg.From, msg.To))
	case deviceproto.FrameDelete:
		var msg deviceproto.DeleteMsg
		if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
			return deviceproto.WriteError(conn, err)
		}
		return s.finishUnary(conn, s.files.Delete(ctx, msg.Path, msg.Dir))
	case deviceproto.FrameChmod:
		var msg deviceproto.ChmodMsg
		if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
			return deviceproto.WriteError(conn, err)
		}
		return s.finishUnary(conn, s.files.Chmod(ctx, msg.Path, msg.Mode))
	case deviceproto.FrameChecksum:
		return s.serveChecksum(ctx, conn, payload)
	case deviceproto.FrameStat:
		return s.serveStat(ctx, conn, payload)
	case deviceproto.FrameOpenRead:
		return s.serveOpenRead(ctx, conn, payload)
	case deviceproto.FrameOpenWrite:
		return s.serveOpenWrite(ctx, conn, payload)
	case deviceproto.FrameWriteVersion:
		return s.serveWriteVersion(ctx, conn, payload)
	case deviceproto.FrameAtomicRename:
		var msg deviceproto.RenameMsg
		if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
			return deviceproto.WriteError(conn, err)
		}
		return s.finishUnary(conn, s.files.AtomicRename(ctx, msg.From, msg.To))
	case deviceproto.FrameStatInfo:
		return s.serveStatInfo(conn, payload)
	case deviceproto.FrameWatch:
		return s.serveWatch(ctx, conn, payload)
	case deviceproto.FramePack:
		return s.servePack(ctx, conn, payload)
	case deviceproto.FrameExtract:
		return s.serveExtract(ctx, conn, payload)
	default:
		return deviceproto.WriteError(conn, fmt.Errorf("%w: unexpected request frame %d", deviceproto.ErrProtocol, byte(kind)))
	}
}

func (s *Server) serveUnary(conn net.Conn, payload []byte, op func(deviceproto.PathMsg) error) error {
	var msg deviceproto.PathMsg
	if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
		return deviceproto.WriteError(conn, err)
	}
	return s.finishUnary(conn, op(msg))
}

// finishUnary reports an operation outcome as FrameOK or an error frame.
func (s *Server) finishUnary(conn net.Conn, err error) error {
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	return deviceproto.WriteFrame(conn, deviceproto.FrameOK, nil)
}

func (s *Server) serveList(ctx context.Context, conn net.Conn, payload []byte) error {
	var msg deviceproto.PathMsg
	if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
		return deviceproto.WriteError(conn, err)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// The client sends nothing after its request, so a read only ends when it hung up: stop reading for nobody.
	go func() {
		_, _ = conn.Read(make([]byte, 1))
		cancel()
	}()
	defer func() { _ = conn.SetReadDeadline(time.Now()) }()
	// A long listing sends empty chunks while it advances, so the client can tell it from a host that hangs. The first
	// one goes out at once and tells the client that it can count on them.
	sign := func() error {
		return deviceproto.WriteMessage(conn, deviceproto.FrameListed, deviceproto.ListChunk{Entries: []base.FileEntry{}})
	}
	if err := sign(); err != nil {
		return err
	}
	advanced := make(chan struct{}, 1)
	listed := make(chan struct{})
	var signs sync.WaitGroup
	signs.Go(func() {
		last := time.Now()
		for {
			select {
			case <-listed:
				return
			case <-advanced:
			}
			if time.Since(last) < listSignInterval {
				continue
			}
			last = time.Now()
			if sign() != nil {
				cancel()
				return
			}
		}
	})
	entries, err := s.files.ListProgress(ctx, msg.Path, func() {
		select {
		case advanced <- struct{}{}:
		default:
		}
	})
	close(listed)
	signs.Wait()
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	for start := 0; start < len(entries); start += ListChunkEntries {
		end := start + ListChunkEntries
		if end > len(entries) {
			end = len(entries)
		}
		if err := deviceproto.WriteMessage(conn, deviceproto.FrameListed, deviceproto.ListChunk{Entries: entries[start:end]}); err != nil {
			return err
		}
	}
	return deviceproto.WriteFrame(conn, deviceproto.FrameEnd, nil)
}

func (s *Server) serveReadFile(ctx context.Context, conn net.Conn, payload []byte) error {
	var msg deviceproto.ReadMsg
	if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
		return deviceproto.WriteError(conn, err)
	}
	if msg.MaxBytes <= 0 || msg.MaxBytes > deviceproto.MaxReadBytes {
		return deviceproto.WriteError(conn, fmt.Errorf("%w: maximum read size must be in (0, %d]", deviceproto.ErrInvalid, deviceproto.MaxReadBytes))
	}
	data, err := s.files.ReadFile(ctx, msg.Path, msg.MaxBytes)
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	return writeFileData(conn, int64(len(data)), data)
}

func (s *Server) serveReadRange(ctx context.Context, conn net.Conn, payload []byte) error {
	var msg deviceproto.RangeMsg
	if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
		return deviceproto.WriteError(conn, err)
	}
	if msg.Offset < 0 {
		return deviceproto.WriteError(conn, fmt.Errorf("%w: read offset must not be negative", deviceproto.ErrInvalid))
	}
	if msg.MaxBytes <= 0 || msg.MaxBytes > deviceproto.MaxReadBytes {
		return deviceproto.WriteError(conn, fmt.Errorf("%w: maximum read size must be in (0, %d]", deviceproto.ErrInvalid, deviceproto.MaxReadBytes))
	}
	file, err := os.Open(s.files.LocalPath(msg.Path))
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	defer func() { _ = file.Close() }()
	stop := context.AfterFunc(ctx, func() { _ = file.Close() })
	defer stop()
	if _, err := file.Seek(msg.Offset, io.SeekStart); err != nil {
		return deviceproto.WriteError(conn, err)
	}
	info, err := file.Stat()
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	if msg.Offset >= info.Size() {
		return writeFileData(conn, info.Size(), nil)
	}
	data, err := io.ReadAll(io.LimitReader(file, msg.MaxBytes))
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	return writeFileData(conn, info.Size(), data)
}

func (s *Server) serveWriteFile(ctx context.Context, conn net.Conn, payload []byte) error {
	var msg deviceproto.WriteMsg
	if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
		return deviceproto.WriteError(conn, err)
	}
	if msg.Size < 0 || msg.Size > deviceproto.MaxWriteFileSize {
		return deviceproto.WriteError(conn, fmt.Errorf("%w: declared write size %d out of bounds", deviceproto.ErrInvalid, msg.Size))
	}
	data, err := readDeclaredData(conn, msg.Size)
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	return s.finishUnary(conn, s.files.WriteFile(ctx, msg.Path, data, msg.Backup))
}

// readDeclaredData collects the data frame stream up to a FrameEnd, refusing
// anything past the declared size.
func readDeclaredData(conn net.Conn, declared int64) ([]byte, error) {
	var buffer bytes.Buffer
	for {
		kind, payload, err := deviceproto.ReadFrame(conn)
		if err != nil {
			return nil, err
		}
		switch kind {
		case deviceproto.FrameData:
			if int64(buffer.Len())+int64(len(payload)) > declared {
				return nil, fmt.Errorf("%w: write payload exceeds declared %d bytes", deviceproto.ErrProtocol, declared)
			}
			buffer.Write(payload)
		case deviceproto.FrameEnd:
			if int64(buffer.Len()) != declared {
				return nil, fmt.Errorf("%w: write payload of %d bytes mismatches declared %d", deviceproto.ErrProtocol, buffer.Len(), declared)
			}
			return buffer.Bytes(), nil
		default:
			return nil, fmt.Errorf("%w: unexpected write stream frame %d", deviceproto.ErrProtocol, byte(kind))
		}
	}
}

func (s *Server) serveChecksum(ctx context.Context, conn net.Conn, payload []byte) error {
	var msg deviceproto.ChecksumMsg
	if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
		return deviceproto.WriteError(conn, err)
	}
	sum, err := s.files.Checksum(ctx, msg.Path, msg.Algorithm)
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	return deviceproto.WriteMessage(conn, deviceproto.FrameChecksumReply, deviceproto.ChecksumReply{Sum: sum})
}

func (s *Server) serveStat(ctx context.Context, conn net.Conn, payload []byte) error {
	var msg deviceproto.PathMsg
	if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
		return deviceproto.WriteError(conn, err)
	}
	size, err := s.files.Size(ctx, msg.Path)
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	return deviceproto.WriteMessage(conn, deviceproto.FrameStatReply, deviceproto.StatReply{Size: size})
}

func (s *Server) serveOpenRead(ctx context.Context, conn net.Conn, payload []byte) error {
	var msg deviceproto.PathMsg
	if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
		return deviceproto.WriteError(conn, err)
	}
	reader, err := s.files.OpenRead(ctx, msg.Path)
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	defer func() { _ = reader.Close() }()
	if err := deviceproto.WriteMessage(conn, deviceproto.FrameOpened, deviceproto.OpenedMsg{Size: reader.Size()}); err != nil {
		return err
	}
	buffer := make([]byte, deviceproto.DataChunkSize)
	for {
		count, readErr := reader.Read(buffer)
		if count > 0 {
			if err := deviceproto.WriteFrame(conn, deviceproto.FrameData, buffer[:count]); err != nil {
				return err
			}
		}
		if errors.Is(readErr, io.EOF) {
			return deviceproto.WriteFrame(conn, deviceproto.FrameEnd, nil)
		}
		if readErr != nil {
			return deviceproto.WriteError(conn, readErr)
		}
	}
}

func (s *Server) serveOpenWrite(ctx context.Context, conn net.Conn, payload []byte) error {
	var msg deviceproto.OpenWriteMsg
	if err := deviceproto.UnmarshalPayload(payload, &msg); err != nil {
		return deviceproto.WriteError(conn, err)
	}
	writer, err := s.files.OpenWrite(ctx, msg.Path, msg.Append)
	if err != nil {
		return deviceproto.WriteError(conn, err)
	}
	if err := deviceproto.WriteMessage(conn, deviceproto.FrameOpened, deviceproto.OpenedMsg{}); err != nil {
		_ = writer.Close()
		return err
	}
	for {
		kind, payload, err := deviceproto.ReadFrame(conn)
		if err != nil {
			_ = writer.Close()
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch kind {
		case deviceproto.FrameData:
			if _, err := writer.Write(payload); err != nil {
				_ = writer.Close()
				return deviceproto.WriteError(conn, err)
			}
		case deviceproto.FrameSync:
			if err := writer.Sync(); err != nil {
				_ = writer.Close()
				return deviceproto.WriteError(conn, err)
			}
			if err := deviceproto.WriteFrame(conn, deviceproto.FrameOK, nil); err != nil {
				_ = writer.Close()
				return err
			}
		case deviceproto.FrameClose:
			err := writer.Close()
			if err != nil {
				return deviceproto.WriteError(conn, err)
			}
			return deviceproto.WriteFrame(conn, deviceproto.FrameOK, nil)
		default:
			_ = writer.Close()
			return deviceproto.WriteError(conn, fmt.Errorf("%w: unexpected write stream frame %d", deviceproto.ErrProtocol, byte(kind)))
		}
	}
}

// writeFileData streams a read reply: the header carries the total size,
// chunks carry the requested window.
func writeFileData(conn net.Conn, size int64, data []byte) error {
	if err := deviceproto.WriteMessage(conn, deviceproto.FrameFileData, deviceproto.FileDataMsg{Size: size}); err != nil {
		return err
	}
	for len(data) > 0 {
		chunk := data
		if len(chunk) > deviceproto.DataChunkSize {
			chunk = chunk[:deviceproto.DataChunkSize]
		}
		if err := deviceproto.WriteFrame(conn, deviceproto.FrameData, chunk); err != nil {
			return err
		}
		data = data[len(chunk):]
	}
	return deviceproto.WriteFrame(conn, deviceproto.FrameEnd, nil)
}
