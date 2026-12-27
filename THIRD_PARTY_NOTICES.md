# Third-Party Notices

BlazeLog incorporates and links the following third-party components in its
database driver (`third_party/go-sqlite3`, server, and CLI binaries; `blazelog-agent`
does not include SQLite, SQLCipher, or OpenSSL):

## mattn/go-sqlite3

- **Version:** `v1.14.55` (modified copy in `third_party/go-sqlite3`)
- **Upstream:** <https://github.com/mattn/go-sqlite3>
- **License:** MIT License ([third_party/go-sqlite3/LICENSE](third_party/go-sqlite3/LICENSE))
- **Modifications:** Replaced embedded SQLite amalgamation with the pinned
  SQLCipher 4 amalgamation, added `SQLiteDriver.KeyHook` to invoke `sqlite3_key`
  before the first database read, and added `sqlite3_sqlcipher.go` C bindings.

## SQLCipher Community Edition

- **Version:** `v4.22.0` (amalgamation built from pinned source archive; see
  `third_party/go-sqlite3/SQLCIPHER_PIN.txt` and `scripts/rebuild-sqlcipher-driver.sh`)
- **Upstream:** <https://github.com/sqlcipher/sqlcipher>
- **License:** BSD-3-Clause License ([third_party/go-sqlite3/LICENSE.SQLCIPHER](third_party/go-sqlite3/LICENSE.SQLCIPHER))
- **Includes:** SQLite (public domain, <https://www.sqlite.org/copyright.html>)

## OpenSSL

- **Version:** `3.5.10` LTS (`libcrypto.a`, statically linked into server and CLI
  release binaries; see `third_party/go-sqlite3/SQLCIPHER_PIN.txt` and
  `scripts/build-openssl.sh`)
- **Upstream:** <https://www.openssl.org/>
- **License:** Apache License 2.0 ([third_party/go-sqlite3/LICENSE.OPENSSL](third_party/go-sqlite3/LICENSE.OPENSSL))
