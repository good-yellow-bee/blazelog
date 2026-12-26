//go:build cgo
// +build cgo

package sqlite3

/*
#cgo CFLAGS: -DSQLITE_HAS_CODEC
#cgo CFLAGS: -DSQLITE_TEMP_STORE=3
#cgo CFLAGS: -DSQLCIPHER_CRYPTO_OPENSSL
#cgo CFLAGS: -DSQLITE_EXTRA_INIT=sqlcipher_extra_init
#cgo CFLAGS: -DSQLITE_EXTRA_SHUTDOWN=sqlcipher_extra_shutdown
#cgo darwin,arm64 CFLAGS: -I/opt/homebrew/opt/openssl@3/include
#cgo darwin,arm64 LDFLAGS: -L/opt/homebrew/opt/openssl@3/lib -lcrypto
#cgo darwin,amd64 LDFLAGS: -lcrypto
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
*/
import "C"
import (
	"errors"
	"math"
	"unsafe"
)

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
		return lastError(c.db)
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
		return lastError(c.db)
	}
	return nil
}
