# Certificates for Agents and Server (mTLS)

Agents and server show each other a certificate from the same certificate authority (CA), your own. The certificates protect the connection; which agent is speaking and which projects it may write to is decided by its [key](../DEPLOYMENT.md#agents).

With the Docker install, `setup.sh` does all of this, see [Certificates](../DEPLOYMENT.md#certificates). This guide is for making the certificates yourself with `blazelog`, for example for an install with [systemd](../DEPLOYMENT.md#systemd). `make build-cli` puts the program in `build/`.

## Make the Certificates

In an empty folder that only you can read:

```sh
blazelog ca init --output-dir ca

# Names and addresses under which agents and browsers reach the server.
# localhost, 127.0.0.1 and ::1 are always included
blazelog cert server --ca-dir ca --name server --out server --hosts logs.example.com,10.0.0.1
blazelog cert server --ca-dir ca --name web --out server --hosts logs.example.com,10.0.0.1

# One for each agent
blazelog cert agent --ca-dir ca --name shop1 --out shop1
```

| File | Goes to | Setting |
|------|---------|---------|
| `ca/ca.key` | nowhere: keep it private, away from the server if you can | |
| `ca/ca.crt` | server and every agent | `server.tls.client_ca_file` on the server, `server.tls.ca_file` on the agent |
| `server/server.crt`, `server/server.key` | server | `server.tls.cert_file`, `key_file` |
| `server/web.crt`, `server/web.key` | server | `server.http_tls.cert_file`, `key_file` |
| `shop1/shop1.crt`, `shop1/shop1.key` | that agent | `server.tls.cert_file`, `key_file` on the agent |

The example configs expect the files in `/etc/blazelog/certs/`, those of the agent as `agent.crt` and `agent.key`. A `.key` file must be readable by the user the program runs as, and by nobody else. All settings: [Configuration Reference](../CONFIGURATION.md).

The CA is valid for 10 years, the others for one year; `--valid-days` changes this. The keys are RSA with 4096 bits. TLS 1.3 is required.

## Check

```sh
# Names and end date
openssl x509 -in server/server.crt -noout -ext subjectAltName -enddate

# From the same CA?
openssl verify -CAfile ca/ca.crt server/server.crt shop1/shop1.crt

# Does the agent trust the server? "Verify return code: 0 (ok)" says yes.
# Does the server take the agent's certificate? A line with "alert" says no
sleep 2 | openssl s_client -connect logs.example.com:9443 -CAfile ca/ca.crt \
  -cert shop1/shop1.crt -key shop1/shop1.key
```

## Renew

Nothing renews certificates by itself. Before the end date run the same `blazelog cert` command again, it overwrites the old files. Copy the new ones and restart the program that uses them. The other side needs no change as long as the CA stays the same.

An expired CA cannot issue anything: the command fails with `CA certificate expired on <date>`. Make a new CA in a new folder, issue all certificates again and replace `ca.crt` everywhere. For an install with `setup.sh` see [Certificates](../DEPLOYMENT.md#certificates).

## Lock Out an Agent

[Remove the agent or give it a new key](../DEPLOYMENT.md#agents); this works at once. A single certificate cannot be revoked. If `ca.key` got into wrong hands, make a new CA in a new folder, issue all certificates again and replace `ca.crt` everywhere.

## Errors

| Message | Cause |
|---------|-------|
| `certificate signed by unknown authority` in the agent's log | `ca_file` of the agent is not from the CA that issued the server's certificate |
| `unknown certificate authority` in the agent's log | The agent's certificate is not from the CA in the server's `client_ca_file` |
| `certificate is valid for ..., not ...` | The name in the agent's `server.address` is missing from the server's certificate: issue it again with `--hosts` |
| `certificate has expired or is not yet valid` | Renew it, or correct the clock of the machine |
| `certificate required` | The server has a `client_ca_file`, but the agent has no `cert_file` and `key_file` |
