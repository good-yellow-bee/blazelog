package storage

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/crypto/pbkdf2"
)

const (
	backupMagic          = "BLZENC01"
	backupSaltSize       = 16
	backupNonceSize      = 12
	backupKeySize        = 32
	backupPBKDF2Iters    = 100000
	backupChunkSize      = 64 * 1024
	backupMaxChunkSize   = 4 * 1024 * 1024
	backupHeaderSize     = 8 + backupSaltSize + backupNonceSize + 4
	backupManifestDomain = "manifest-mac:"
	keyCheckDomain       = "new-db-key-check:"
	keyCheckPBKDF2Iters  = 256000 // as SQLCipher 4, so guessing is no cheaper than with the database file
)

func deriveBackupKey(password, salt []byte) []byte {
	return pbkdf2.Key(password, salt, backupPBKDF2Iters, backupKeySize, sha256.New)
}

func makeChunkNonce(baseNonce []byte, chunkIdx uint64) []byte {
	nonce := make([]byte, backupNonceSize)
	copy(nonce, baseNonce)
	var idxBytes [8]byte
	binary.BigEndian.PutUint64(idxBytes[:], chunkIdx)
	for i := 0; i < 8; i++ {
		nonce[backupNonceSize-8+i] ^= idxBytes[i]
	}
	return nonce
}

func makeChunkAAD(opID, fileName string, chunkSize uint32, chunkIdx uint64, isFinal byte) []byte {
	aad := make([]byte, 0, len(backupMagic)+4+len(opID)+1+len(fileName)+1+8+1)
	aad = append(aad, backupMagic...)
	var szBytes [4]byte
	binary.BigEndian.PutUint32(szBytes[:], chunkSize)
	aad = append(aad, szBytes[:]...)
	aad = append(aad, opID...)
	aad = append(aad, 0)
	aad = append(aad, fileName...)
	aad = append(aad, 0)
	var idxBytes [8]byte
	binary.BigEndian.PutUint64(idxBytes[:], chunkIdx)
	aad = append(aad, idxBytes[:]...)
	aad = append(aad, isFinal)
	return aad
}

// encryptStreamToFile encrypts src in 64 KiB AES-256-GCM chunks to dstPath using a unique
// per-file random salt and base nonce, returning plaintext SHA-256, stored ciphertext SHA-256,
// and plaintext byte length. The output file is synced before closing.
func encryptStreamToFile(src io.Reader, dstPath string, backupKey []byte, opID, fileName string) (plainSHA, storedSHA string, plainSize int64, err error) {
	if len(backupKey) == 0 {
		return "", "", 0, errors.New("backup encryption key is required")
	}

	salt := make([]byte, backupSaltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", "", 0, fmt.Errorf("generate backup salt: %w", err)
	}
	baseNonce := make([]byte, backupNonceSize)
	if _, err := rand.Read(baseNonce); err != nil {
		return "", "", 0, fmt.Errorf("generate backup nonce: %w", err)
	}

	derivedKey := deriveBackupKey(backupKey, salt)
	defer clear(derivedKey)

	block, err := aes.NewCipher(derivedKey)
	if err != nil {
		return "", "", 0, fmt.Errorf("create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", 0, fmt.Errorf("create GCM: %w", err)
	}

	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", "", 0, fmt.Errorf("create encrypted backup file %s: %w", dstPath, err)
	}
	defer func() {
		if dst != nil {
			_ = dst.Close()
		}
		if err != nil {
			_ = os.Remove(dstPath)
		}
	}()

	storedHash := sha256.New()
	plainHash := sha256.New()
	out := io.MultiWriter(dst, storedHash)

	var header [backupHeaderSize]byte
	copy(header[0:8], backupMagic)
	copy(header[8:8+backupSaltSize], salt)
	copy(header[8+backupSaltSize:8+backupSaltSize+backupNonceSize], baseNonce)
	binary.BigEndian.PutUint32(header[backupHeaderSize-4:], backupChunkSize)
	if _, err := out.Write(header[:]); err != nil {
		return "", "", 0, fmt.Errorf("write backup header: %w", err)
	}

	buf := make([]byte, backupChunkSize)
	defer clear(buf)
	var chunkIdx uint64
	var frameHdr [5]byte

	writeChunk := func(plain []byte, isFinal byte) error {
		if len(plain) > 0 {
			_, _ = plainHash.Write(plain)
			plainSize += int64(len(plain))
		}
		nonce := makeChunkNonce(baseNonce, chunkIdx)
		aad := makeChunkAAD(opID, fileName, backupChunkSize, chunkIdx, isFinal)
		ct := gcm.Seal(nil, nonce, plain, aad)
		binary.BigEndian.PutUint32(frameHdr[0:4], uint32(len(ct)))
		frameHdr[4] = isFinal
		if _, err := out.Write(frameHdr[:]); err != nil {
			return fmt.Errorf("write encrypted chunk header: %w", err)
		}
		if _, err := out.Write(ct); err != nil {
			return fmt.Errorf("write encrypted chunk payload: %w", err)
		}
		chunkIdx++
		return nil
	}

	// Read one chunk ahead so we know definitively which chunk is final without needing EOF lookahead errors.
	n, rerr := io.ReadFull(src, buf)
	if errors.Is(rerr, io.EOF) {
		if err := writeChunk(nil, 1); err != nil {
			return "", "", 0, err
		}
	} else if errors.Is(rerr, io.ErrUnexpectedEOF) {
		if err := writeChunk(buf[:n], 1); err != nil {
			return "", "", 0, err
		}
	} else if rerr != nil {
		return "", "", 0, fmt.Errorf("read source stream: %w", rerr)
	} else {
		nextBuf := make([]byte, backupChunkSize)
		defer clear(nextBuf)
		cur := buf[:n]
		for {
			m, nextErr := io.ReadFull(src, nextBuf)
			if errors.Is(nextErr, io.EOF) {
				if err := writeChunk(cur, 1); err != nil {
					return "", "", 0, err
				}
				break
			}
			if errors.Is(nextErr, io.ErrUnexpectedEOF) {
				if err := writeChunk(cur, 0); err != nil {
					return "", "", 0, err
				}
				if err := writeChunk(nextBuf[:m], 1); err != nil {
					return "", "", 0, err
				}
				break
			}
			if nextErr != nil {
				return "", "", 0, fmt.Errorf("read source stream: %w", nextErr)
			}
			if err := writeChunk(cur, 0); err != nil {
				return "", "", 0, err
			}
			buf, nextBuf = nextBuf, buf
			cur = buf[:m]
		}
	}

	if err := syncFileHandle(dst); err != nil {
		return "", "", 0, fmt.Errorf("fsync encrypted backup file %s: %w", dstPath, err)
	}
	if err := dst.Close(); err != nil {
		dst = nil
		return "", "", 0, fmt.Errorf("close encrypted backup file %s: %w", dstPath, err)
	}
	dst = nil

	return hex.EncodeToString(plainHash.Sum(nil)), hex.EncodeToString(storedHash.Sum(nil)), plainSize, nil
}

// decryptFileToFile decrypts a BLZENC01 streaming encrypted file into dstPath, verifying
// authentication tags, chunk ordering, opID/fileName binding, and final-chunk marker.
func decryptFileToFile(srcPath, dstPath string, backupKey []byte, opID, fileName string) (plainSHA, storedSHA string, plainSize int64, err error) {
	if len(backupKey) == 0 {
		return "", "", 0, errors.New("backup decryption key is required")
	}

	src, err := os.Open(srcPath)
	if err != nil {
		return "", "", 0, fmt.Errorf("open encrypted backup file %s: %w", srcPath, err)
	}
	defer src.Close()

	storedHash := sha256.New()
	in := io.TeeReader(src, storedHash)

	var header [backupHeaderSize]byte
	if _, err := io.ReadFull(in, header[:]); err != nil {
		return "", "", 0, fmt.Errorf("read encrypted backup header %s: %w", srcPath, err)
	}
	if string(header[0:8]) != backupMagic {
		return "", "", 0, fmt.Errorf("invalid encrypted backup header in %s", srcPath)
	}
	salt := header[8 : 8+backupSaltSize]
	baseNonce := header[8+backupSaltSize : 8+backupSaltSize+backupNonceSize]
	chunkSize := binary.BigEndian.Uint32(header[backupHeaderSize-4:])
	if chunkSize == 0 || chunkSize > backupMaxChunkSize {
		return "", "", 0, fmt.Errorf("invalid encrypted backup chunk size %d in %s", chunkSize, srcPath)
	}

	derivedKey := deriveBackupKey(backupKey, salt)
	defer clear(derivedKey)

	block, err := aes.NewCipher(derivedKey)
	if err != nil {
		return "", "", 0, fmt.Errorf("create AES cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", 0, fmt.Errorf("create GCM: %w", err)
	}

	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", "", 0, fmt.Errorf("create restored file %s: %w", dstPath, err)
	}
	defer func() {
		if dst != nil {
			_ = dst.Close()
		}
		if err != nil {
			_ = os.Remove(dstPath)
		}
	}()

	plainHash := sha256.New()
	out := io.MultiWriter(dst, plainHash)

	maxCiphertextLen := chunkSize + uint32(gcm.Overhead())
	var frameHdr [5]byte
	var chunkIdx uint64
	sawFinal := false

	for {
		_, err := io.ReadFull(in, frameHdr[:])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return "", "", 0, fmt.Errorf("read encrypted chunk header %d in %s: %w", chunkIdx, srcPath, err)
		}
		if sawFinal {
			return "", "", 0, fmt.Errorf("unexpected trailing data after final chunk in %s", srcPath)
		}
		ctLen := binary.BigEndian.Uint32(frameHdr[0:4])
		isFinal := frameHdr[4]
		if isFinal != 0 && isFinal != 1 {
			return "", "", 0, fmt.Errorf("invalid final flag %d in %s", isFinal, srcPath)
		}
		if ctLen < uint32(gcm.Overhead()) || ctLen > maxCiphertextLen {
			return "", "", 0, fmt.Errorf("invalid encrypted chunk size %d in %s", ctLen, srcPath)
		}

		ct := make([]byte, ctLen)
		if _, err := io.ReadFull(in, ct); err != nil {
			return "", "", 0, fmt.Errorf("read encrypted chunk %d in %s: %w", chunkIdx, srcPath, err)
		}
		nonce := makeChunkNonce(baseNonce, chunkIdx)
		aad := makeChunkAAD(opID, fileName, chunkSize, chunkIdx, isFinal)
		plain, err := gcm.Open(nil, nonce, ct, aad)
		if err != nil {
			return "", "", 0, fmt.Errorf("authenticate/decrypt chunk %d of %s (wrong BLAZELOG_BACKUP_KEY or tampered backup): %w", chunkIdx, fileName, err)
		}
		if len(plain) > 0 {
			if _, err := out.Write(plain); err != nil {
				clear(plain)
				return "", "", 0, fmt.Errorf("write restored file %s: %w", dstPath, err)
			}
			plainSize += int64(len(plain))
			clear(plain)
		}
		chunkIdx++
		if isFinal == 1 {
			sawFinal = true
		}
	}

	if !sawFinal {
		return "", "", 0, fmt.Errorf("truncated encrypted backup file %s: missing final chunk", srcPath)
	}
	if err := syncFileHandle(dst); err != nil {
		return "", "", 0, fmt.Errorf("fsync restored file %s: %w", dstPath, err)
	}
	if err := dst.Close(); err != nil {
		dst = nil
		return "", "", 0, fmt.Errorf("close restored file %s: %w", dstPath, err)
	}
	dst = nil

	return hex.EncodeToString(plainHash.Sum(nil)), hex.EncodeToString(storedHash.Sum(nil)), plainSize, nil
}

func computeManifestMAC(payload []byte, backupKey []byte, salt []byte) string {
	domainSalt := make([]byte, 0, len(backupManifestDomain)+len(salt))
	domainSalt = append(domainSalt, backupManifestDomain...)
	domainSalt = append(domainSalt, salt...)
	macKey := deriveBackupKey(backupKey, domainSalt)
	defer clear(macKey)

	mac := hmac.New(sha256.New, macKey)
	_, _ = mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil))
}

func verifyManifestMAC(payload []byte, backupKey []byte, saltHex, wantMACHex string) error {
	salt, err := hex.DecodeString(saltHex)
	if err != nil || len(salt) != backupSaltSize {
		return errors.New("invalid manifest MAC salt")
	}
	gotHex := computeManifestMAC(payload, backupKey, salt)
	got, err := hex.DecodeString(gotHex)
	if err != nil {
		return err
	}
	want, err := hex.DecodeString(wantMACHex)
	if err != nil || !hmac.Equal(got, want) {
		return errors.New("backup manifest authentication failed (wrong BLAZELOG_BACKUP_KEY or tampered manifest)")
	}
	return nil
}

// newKeyCheck returns "salt:value", which recognizes dbKey later without revealing it.
func newKeyCheck(dbKey []byte) (string, error) {
	salt := make([]byte, backupSaltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate key check salt: %w", err)
	}
	return hex.EncodeToString(salt) + ":" + hex.EncodeToString(deriveKeyCheck(dbKey, salt)), nil
}

func deriveKeyCheck(dbKey, salt []byte) []byte {
	return pbkdf2.Key(dbKey, append([]byte(keyCheckDomain), salt...), keyCheckPBKDF2Iters, backupKeySize, sha512.New)
}

func verifyKeyCheck(check string, dbKey []byte) error {
	saltHex, valueHex, _ := strings.Cut(check, ":")
	salt, saltErr := hex.DecodeString(saltHex)
	value, valueErr := hex.DecodeString(valueHex)
	if saltErr != nil || valueErr != nil || len(salt) != backupSaltSize || len(value) != backupKeySize {
		return errors.New("the operation record has no valid check value for BLAZELOG_DB_KEY")
	}
	if !hmac.Equal(value, deriveKeyCheck(dbKey, salt)) {
		return errors.New("BLAZELOG_DB_KEY is not the new key this operation started with")
	}
	return nil
}

// copyStreamToFile copies src verbatim into dstPath, computing SHA-256 and fsyncing dstPath.
func copyStreamToFile(src io.Reader, dstPath string) (shaHex string, size int64, err error) {
	dst, err := os.OpenFile(dstPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", 0, fmt.Errorf("create copy %s: %w", dstPath, err)
	}
	defer func() {
		if dst != nil {
			_ = dst.Close()
		}
		if err != nil {
			_ = os.Remove(dstPath)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), src)
	if err != nil {
		return "", 0, fmt.Errorf("copy to %s: %w", dstPath, err)
	}
	if err := syncFileHandle(dst); err != nil {
		return "", 0, fmt.Errorf("fsync %s: %w", dstPath, err)
	}
	if err := dst.Close(); err != nil {
		dst = nil
		return "", 0, fmt.Errorf("close %s: %w", dstPath, err)
	}
	dst = nil
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// ensureDistinctKeys rejects keys that are byte-for-byte identical.
func ensureDistinctKeys(nameA string, keyA []byte, nameB string, keyB []byte) error {
	if len(keyA) > 0 && len(keyB) > 0 && bytes.Equal(keyA, keyB) {
		return fmt.Errorf("%s must be distinct from %s", nameA, nameB)
	}
	return nil
}
