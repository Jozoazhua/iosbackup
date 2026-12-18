package app

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"iosbackup/internal/i18n"
)

// 只解开 ManifestKey 所指的密码保护类别，不尝试其他凭据或访问文件内容。
func unlockBackupManifest(ctx context.Context, manifest map[string]any, password string, out *[32]byte) error {
	raw, _ := manifest["BackupKeyBag"].([]byte)
	wrapped, _ := manifest["ManifestKey"].([]byte)
	bag, ok := parseBackupKeybag(raw)
	if !ok || len(wrapped) != 44 || manifest["IsEncrypted"] != true {
		return plistCorrupt(nil)
	}
	for _, group := range bag.keys {
		if binary.BigEndian.Uint32(group["CLAS"]) != binary.LittleEndian.Uint32(wrapped[:4]) {
			continue
		}
		if binary.BigEndian.Uint32(group["WRAP"]) != 2 || binary.BigEndian.Uint32(group["KTYP"]) != 0 {
			return errBackupIndexEncrypted
		}
		key := bag.passwordKey(ctx, password)
		if key == nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return plistCorrupt(nil)
		}
		defer clear(key)
		var classKey [32]byte
		defer clear(classKey[:])
		if !unwrapBackupKey(key, group["WPKY"], &classKey) {
			return indexReadError(i18n.BackupPasswordIncorrect, errBackupIndexEncrypted, nil)
		}
		if !unwrapBackupKey(classKey[:], wrapped[4:], out) {
			return plistCorrupt(nil)
		}
		return nil
	}
	return plistCorrupt(nil)
}

// SQLite 数据库由完整页面组成。兼容未填充和末尾额外一个 PKCS#7 块的清单。
func decryptBackupManifest(ctx context.Context, src io.Reader, size int64, dst io.Writer, key *[32]byte) error {
	if size < 512 || size%aes.BlockSize != 0 {
		return plistCorrupt(nil)
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return err
	}
	cbc := cipher.NewCBCDecrypter(block, make([]byte, aes.BlockSize))
	buf := make([]byte, 256<<10)
	defer clear(buf)
	padding := int64(0)
	for left := size; left > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		chunk := buf[:min(int64(len(buf)), left)]
		if _, err := io.ReadFull(src, chunk); err != nil {
			return err
		}
		cbc.CryptBlocks(chunk, chunk)
		if left == size {
			pageSize := int64(binary.BigEndian.Uint16(chunk[16:18]))
			if pageSize == 1 {
				pageSize = 65536
			}
			if !bytes.HasPrefix(chunk, []byte("SQLite format 3\x00")) || pageSize < 512 || pageSize&(pageSize-1) != 0 || size < pageSize {
				return plistCorrupt(nil)
			}
			padding = size % pageSize
			if padding != 0 && padding != aes.BlockSize {
				return plistCorrupt(nil)
			}
		}
		left -= int64(len(chunk))
		if left == 0 && padding != 0 {
			if !bytes.HasSuffix(chunk, bytes.Repeat([]byte{aes.BlockSize}, aes.BlockSize)) {
				return plistCorrupt(nil)
			}
			chunk = chunk[:len(chunk)-aes.BlockSize]
		}
		if _, err := dst.Write(chunk); err != nil {
			return err
		}
	}
	return nil
}

func (m *backupIndexCoordinator) analyzeEncryptedBackup(ctx context.Context, src backupIndexSource) (analysis *backupAnalysis, err error) {
	var builder backupAnalysisBuilder
	if err := m.visitEncryptedBackup(ctx, src, builder.add); err != nil {
		return nil, err
	}
	return builder.finish(), nil
}

func (m *backupIndexCoordinator) visitEncryptedBackup(ctx context.Context, src backupIndexSource, visit func(backupIndexRecord, int64) error) (err error) {
	env, err := m.app.backupPasswordEnvAt(src.UDID, filepath.Dir(src.Directory))
	if err != nil {
		return err
	}
	if len(env) == 0 {
		return indexReadError(i18n.BackupPasswordMissing, errBackupIndexEncrypted, nil)
	}
	root, err := openBackupIndexRoot(src)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := requireStableBackupManifest(root, "Manifest.db"); err != nil {
		return err
	}
	manifest, err := m.app.plistLimit().readPlist(ctx, root, "Manifest.plist", nil)
	if err != nil {
		return err
	}
	var key [32]byte
	defer clear(key[:])
	if err := unlockBackupManifest(ctx, manifest, strings.TrimPrefix(env[0], "BACKUP_PASSWORD="), &key); err != nil {
		return err
	}
	file, info, err := openBackupIndexRegular(root, "Manifest.db")
	if err != nil {
		return err
	}
	defer file.Close()

	tmp, err := m.store.stageManifest(src, info.Size())
	if err != nil {
		return err
	}
	reserved := info.Size()
	defer func() {
		m.store.mu.Lock()
		defer m.store.mu.Unlock()
		m.store.reserved -= reserved
		if cleanupErr := errors.Join(tmp.Close(), os.Remove(tmp.Name())); cleanupErr != nil {
			err = errors.Join(err, cleanupErr)
		}
	}()
	if err := decryptBackupManifest(ctx, file, info.Size(), tmp, &key); err != nil {
		return err
	}
	clear(key[:])
	// The next manifest's budget check sees the completed file in diskUsage.
	m.store.mu.Lock()
	m.store.reserved -= reserved
	reserved = 0
	m.store.mu.Unlock()
	emit := func(row backupManifestRow) error {
		if row.Flags != 1 {
			return nil
		}
		size, err := src.backupObjectSize(root, row.FileID)
		if err != nil {
			return err
		}
		return visit(backupIndexRecord{FileID: row.FileID, Domain: row.Domain, RelativePath: row.RelativePath}, size)
	}
	if m.app.manifestRows != nil {
		err = m.app.manifestRows(ctx, tmp.Name(), emit)
	} else {
		err = streamBackupManifestFileRows(ctx, cmdSQLite3, tmp, emit)
	}
	if err != nil {
		return err
	}
	if err := requireStableBackupManifest(root, "Manifest.db"); err != nil {
		return err
	}
	return nil
}

// 大清单可能超过容器 /tmp。与并发 CSV 生成共用索引空间预算和暂存文件回收规则。
func (s *backupIndexStore) stageManifest(src backupIndexSource, size int64) (*os.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	dir, err := s.directory(src, true)
	if err != nil {
		return nil, err
	}
	s.cleanupAllUnsafe()
	used, err := s.diskUsage()
	if err != nil {
		return nil, err
	}
	if size > s.limits.CacheBytes-used-s.reserved {
		return nil, errBackupIndexLimit
	}
	tmp, err := os.CreateTemp(dir, ".staging-manifest-*")
	if err == nil {
		s.reserved += size
	}
	return tmp, err
}
