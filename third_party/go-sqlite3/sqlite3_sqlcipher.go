//go:build cgo
// +build cgo

package sqlite3

/*
#cgo CFLAGS: -DSQLITE_HAS_CODEC
#cgo CFLAGS: -DSQLITE_TEMP_STORE=3
#cgo CFLAGS: -DSQLCIPHER_CRYPTO_OPENSSL
#cgo CFLAGS: -DSQLITE_EXTRA_INIT_MUTEXED=sqlcipher_extra_init
#cgo CFLAGS: -DSQLITE_EXTRA_INIT=sqlcipher_extra_init
#cgo CFLAGS: -DSQLITE_EXTRA_SHUTDOWN=sqlcipher_extra_shutdown
#cgo darwin,arm64 CFLAGS: -I/opt/homebrew/opt/openssl@3/include
#cgo darwin,arm64 LDFLAGS: -L/opt/homebrew/opt/openssl@3/lib -lcrypto
#cgo darwin,amd64 CFLAGS: -I/usr/local/opt/openssl@3/include
#cgo darwin,amd64 LDFLAGS: -L/usr/local/opt/openssl@3/lib -lcrypto
#cgo linux LDFLAGS: -lcrypto
#cgo windows LDFLAGS: -lcrypto -lws2_32 -lcrypt32 -lbcrypt

#include "sqlite3-binding.h"
#include <stdlib.h>
#include <string.h>

static void _sqlcipher_zero_and_free(void *ptr, size_t n) {
	if (ptr == NULL) {
		return;
	}
	volatile unsigned char *p = (volatile unsigned char *)ptr;
	while (n--) {
		*p++ = 0;
	}
	free(ptr);
}

static int _sqlcipher_key(sqlite3 *db, const void *key, int nKey) {
	return sqlite3_key(db, key, nKey);
}

static int _sqlcipher_key_v2(sqlite3 *db, const char *zDbName, const void *key, int nKey) {
	return sqlite3_key_v2(db, zDbName, key, nKey);
}

static int _sqlcipher_set_no_ckpt_on_close(sqlite3 *db, int enable) {
	int out = 0;
	return sqlite3_db_config(db, SQLITE_DBCONFIG_NO_CKPT_ON_CLOSE, enable ? 1 : 0, &out);
}

// _sqlcipher_read_file_header reads up to nBuf bytes from offset 0 through SQLite's
// default VFS using SQLITE_OPEN_MAIN_DB|SQLITE_OPEN_READONLY so unixClose preserves
// any POSIX advisory locks already held by other SQLite connections in this process.
static int _sqlcipher_read_file_header(const char *path, void *buf, int nBuf, int *nRead) {
	*nRead = 0;
	int rc = sqlite3_initialize();
	if (rc != SQLITE_OK) {
		return rc;
	}
	sqlite3_vfs *vfs = sqlite3_vfs_find(NULL);
	if (vfs == NULL) {
		return SQLITE_ERROR;
	}
	int maxPath = vfs->mxPathname;
	if (maxPath < 512) {
		maxPath = 512;
	}
	char *fullPath = (char *)calloc(1, (size_t)maxPath + 1);
	if (fullPath == NULL) {
		return SQLITE_NOMEM;
	}
	rc = vfs->xFullPathname(vfs, path, maxPath, fullPath);
	if (rc != SQLITE_OK && rc != SQLITE_OK_SYMLINK) {
		free(fullPath);
		return rc;
	}
	// Construct a valid sqlite3_filename (with the 4-NUL header and trailing URI list
	// layout expected by winOpen/unixOpen when SQLITE_OPEN_MAIN_DB is set).
	sqlite3_filename zName = sqlite3_create_filename(fullPath, "", "", 0, NULL);
	free(fullPath);
	if (zName == NULL) {
		return SQLITE_NOMEM;
	}
	sqlite3_file *pFile = (sqlite3_file *)calloc(1, (size_t)vfs->szOsFile);
	if (pFile == NULL) {
		sqlite3_free_filename(zName);
		return SQLITE_NOMEM;
	}
	int flags = SQLITE_OPEN_MAIN_DB | SQLITE_OPEN_READONLY;
	int outFlags = 0;
	rc = vfs->xOpen(vfs, zName, pFile, flags, &outFlags);
	if (rc != SQLITE_OK) {
		if (pFile->pMethods != NULL) {
			pFile->pMethods->xClose(pFile);
		}
		free(pFile);
		sqlite3_free_filename(zName);
		return rc;
	}
	sqlite3_int64 fileSize = 0;
	rc = pFile->pMethods->xFileSize(pFile, &fileSize);
	if (rc == SQLITE_OK) {
		int toRead = nBuf;
		if (fileSize < (sqlite3_int64)toRead) {
			toRead = (int)fileSize;
		}
		if (toRead > 0) {
			rc = pFile->pMethods->xRead(pFile, buf, toRead, 0);
			if (rc == SQLITE_OK) {
				*nRead = toRead;
			}
		}
	}
	pFile->pMethods->xClose(pFile);
	free(pFile);
	sqlite3_free_filename(zName);
	return rc;
}

typedef struct {
	sqlite3_file *pFile;
	sqlite3_filename zName;
	sqlite3_int64 fileSize;
} _sqlcipher_vfs_reader;

static int _sqlcipher_vfs_reader_open(const char *path, _sqlcipher_vfs_reader **out) {
	*out = NULL;
	int rc = sqlite3_initialize();
	if (rc != SQLITE_OK) {
		return rc;
	}
	sqlite3_vfs *vfs = sqlite3_vfs_find(NULL);
	if (vfs == NULL) {
		return SQLITE_ERROR;
	}
	int maxPath = vfs->mxPathname;
	if (maxPath < 512) {
		maxPath = 512;
	}
	char *fullPath = (char *)calloc(1, (size_t)maxPath + 1);
	if (fullPath == NULL) {
		return SQLITE_NOMEM;
	}
	rc = vfs->xFullPathname(vfs, path, maxPath, fullPath);
	if (rc != SQLITE_OK && rc != SQLITE_OK_SYMLINK) {
		free(fullPath);
		return rc;
	}
	sqlite3_filename zName = sqlite3_create_filename(fullPath, "", "", 0, NULL);
	free(fullPath);
	if (zName == NULL) {
		return SQLITE_NOMEM;
	}
	sqlite3_file *pFile = (sqlite3_file *)calloc(1, (size_t)vfs->szOsFile);
	if (pFile == NULL) {
		sqlite3_free_filename(zName);
		return SQLITE_NOMEM;
	}
	int flags = SQLITE_OPEN_MAIN_DB | SQLITE_OPEN_READONLY;
	int outFlags = 0;
	rc = vfs->xOpen(vfs, zName, pFile, flags, &outFlags);
	if (rc != SQLITE_OK) {
		if (pFile->pMethods != NULL) {
			pFile->pMethods->xClose(pFile);
		}
		free(pFile);
		sqlite3_free_filename(zName);
		return rc;
	}
	sqlite3_int64 fileSize = 0;
	rc = pFile->pMethods->xFileSize(pFile, &fileSize);
	if (rc != SQLITE_OK) {
		pFile->pMethods->xClose(pFile);
		free(pFile);
		sqlite3_free_filename(zName);
		return rc;
	}
	_sqlcipher_vfs_reader *r = (_sqlcipher_vfs_reader *)calloc(1, sizeof(_sqlcipher_vfs_reader));
	if (r == NULL) {
		pFile->pMethods->xClose(pFile);
		free(pFile);
		sqlite3_free_filename(zName);
		return SQLITE_NOMEM;
	}
	r->pFile = pFile;
	r->zName = zName;
	r->fileSize = fileSize;
	*out = r;
	return SQLITE_OK;
}

static int _sqlcipher_vfs_reader_read(_sqlcipher_vfs_reader *r, void *buf, int nBuf, sqlite3_int64 offset, int *nRead) {
	*nRead = 0;
	if (r == NULL || r->pFile == NULL || offset < 0) {
		return SQLITE_MISUSE;
	}
	if (offset >= r->fileSize || nBuf <= 0) {
		return SQLITE_OK;
	}
	sqlite3_int64 remaining = r->fileSize - offset;
	int toRead = nBuf;
	if (remaining < (sqlite3_int64)toRead) {
		toRead = (int)remaining;
	}
	int rc = r->pFile->pMethods->xRead(r->pFile, buf, toRead, offset);
	if (rc == SQLITE_OK) {
		*nRead = toRead;
	}
	return rc;
}

static void _sqlcipher_vfs_reader_close(_sqlcipher_vfs_reader *r) {
	if (r == NULL) {
		return;
	}
	if (r->pFile != NULL) {
		if (r->pFile->pMethods != NULL) {
			r->pFile->pMethods->xClose(r->pFile);
		}
		free(r->pFile);
	}
	if (r->zName != NULL) {
		sqlite3_free_filename(r->zName);
	}
	free(r);
}
*/
import "C"
import (
	"errors"
	"fmt"
	"io"
	"math"
	"unsafe"
)

// callError never returns nil: SQLCipher can fail without setting the error of the handle.
func (c *SQLiteConn) callError(rv C.int) error {
	if err := lastError(c.db); err != nil {
		return err
	}
	return Error{Code: ErrNo(rv), err: C.GoString(C.sqlite3_errstr(rv))}
}

// Key sets the SQLCipher encryption key on the main database using sqlite3_key.
// It must be called before any page read on the connection.
func (c *SQLiteConn) Key(key []byte) error {
	if len(key) == 0 {
		return errors.New("sqlcipher: empty key")
	}
	if len(key) > math.MaxInt32 {
		return errors.New("sqlcipher: key too long")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.db == nil {
		return errors.New("sqlcipher: connection is closed")
	}
	buf := C.CBytes(key)
	defer C._sqlcipher_zero_and_free(buf, C.size_t(len(key)))
	rv := C._sqlcipher_key(c.db, buf, C.int(len(key)))
	if rv != C.SQLITE_OK {
		return c.callError(rv)
	}
	return nil
}

// KeyV2 sets the SQLCipher encryption key on the named database using sqlite3_key_v2.
func (c *SQLiteConn) KeyV2(dbName string, key []byte) error {
	if len(key) == 0 {
		return errors.New("sqlcipher: empty key")
	}
	if len(key) > math.MaxInt32 {
		return errors.New("sqlcipher: key too long")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.db == nil {
		return errors.New("sqlcipher: connection is closed")
	}
	cname := C.CString(dbName)
	defer C.free(unsafe.Pointer(cname))
	buf := C.CBytes(key)
	defer C._sqlcipher_zero_and_free(buf, C.size_t(len(key)))
	rv := C._sqlcipher_key_v2(c.db, cname, buf, C.int(len(key)))
	if rv != C.SQLITE_OK {
		return c.callError(rv)
	}
	return nil
}

// SetNoCkptOnClose toggles SQLITE_DBCONFIG_NO_CKPT_ON_CLOSE on the connection.
func (c *SQLiteConn) SetNoCkptOnClose(enable bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.db == nil {
		return errors.New("sqlcipher: connection is closed")
	}
	val := C.int(0)
	if enable {
		val = 1
	}
	rv := C._sqlcipher_set_no_ckpt_on_close(c.db, val)
	if rv != C.SQLITE_OK {
		return c.callError(rv)
	}
	return nil
}

// ReadFileHeader reads up to maxBytes from the beginning of path through SQLite's
// locking-aware VFS without dropping POSIX advisory locks held by open connections.
func ReadFileHeader(path string, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 || maxBytes > math.MaxInt32 {
		return nil, errors.New("sqlcipher: invalid header read length")
	}
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	buf := make([]byte, maxBytes)
	var nRead C.int
	rv := C._sqlcipher_read_file_header(cpath, unsafe.Pointer(&buf[0]), C.int(maxBytes), &nRead)
	if rv != C.SQLITE_OK {
		return nil, fmt.Errorf("sqlcipher: read file header (rc=%d)", int(rv))
	}
	return buf[:int(nRead)], nil
}

// VFSReader reads a database file sequentially through SQLite's locking-aware VFS
// so closing it does not drop POSIX advisory locks held by other SQLite connections
// in the same process.
type VFSReader struct {
	r      *C._sqlcipher_vfs_reader
	offset int64
}

// OpenVFSReader opens path read-only through SQLite's default VFS.
func OpenVFSReader(path string) (*VFSReader, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var r *C._sqlcipher_vfs_reader
	rv := C._sqlcipher_vfs_reader_open(cpath, &r)
	if rv != C.SQLITE_OK {
		return nil, fmt.Errorf("sqlcipher: open vfs reader (rc=%d)", int(rv))
	}
	return &VFSReader{r: r}, nil
}

// Size returns the file size observed when opening the reader.
func (v *VFSReader) Size() int64 {
	if v == nil || v.r == nil {
		return 0
	}
	return int64(v.r.fileSize)
}

// Read implements io.Reader over the VFS file handle.
func (v *VFSReader) Read(p []byte) (int, error) {
	if v == nil || v.r == nil {
		return 0, errors.New("sqlcipher: vfs reader is closed")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if v.offset >= int64(v.r.fileSize) {
		return 0, io.EOF
	}
	chunk := len(p)
	if chunk > math.MaxInt32 {
		chunk = math.MaxInt32
	}
	var nRead C.int
	rv := C._sqlcipher_vfs_reader_read(v.r, unsafe.Pointer(&p[0]), C.int(chunk), C.sqlite3_int64(v.offset), &nRead)
	if rv != C.SQLITE_OK {
		return 0, fmt.Errorf("sqlcipher: vfs read (rc=%d)", int(rv))
	}
	if nRead == 0 {
		return 0, io.EOF
	}
	v.offset += int64(nRead)
	return int(nRead), nil
}

// Close closes the underlying VFS file handle.
func (v *VFSReader) Close() error {
	if v == nil || v.r == nil {
		return nil
	}
	C._sqlcipher_vfs_reader_close(v.r)
	v.r = nil
	return nil
}
