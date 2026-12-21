#!/bin/sh
# Generates the key material of the secrets that apply.sh creates if they are
# missing, as the installer of kagent does (go/core/pkg/install of kagent).
set -eu

cd "$WORK_DIR"

# key writes an ECDSA P-384 private key as PKCS#8 in PEM and DER.
key() {
  openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-384 -out "$1.key.pem"
  # pkey writes EC keys in DER as SEC 1, not PKCS#8.
  openssl pkcs8 -topk8 -nocrypt -in "$1.key.pem" -outform DER -out "$1.key.der"
}

# ca writes a self-signed CA that is valid for a year, in PEM and DER.
ca() {
  key "$1"
  openssl req -x509 -new -key "$1.key.pem" -sha384 -days 365 \
    -subj "/CN=$(openssl rand -hex 16)" \
    -addext "basicConstraints=critical,CA:TRUE" \
    -addext "keyUsage=critical,digitalSignature,keyCertSign" \
    -out "$1.crt.pem"
  openssl x509 -in "$1.crt.pem" -outform DER -out "$1.crt.der"
}

# jwt writes a signing key and its uncompressed public point, the last 97
# bytes of its SubjectPublicKeyInfo.
jwt() {
  key "$1"
  openssl pkey -in "$1.key.pem" -pubout -outform DER -out "$1.pub.der"
  tail -c 97 "$1.pub.der" >"$1.point"
}

for name in $CA_POOLS; do
  ca "$name"
done

for name in $JWT_POOLS; do
  jwt "$name"
done

# Hex passwords need no escaping in connection strings.
for user in $POSTGRES_USERS; do
  openssl rand -hex 32 | tr -d '\n' >"$user.password"
done
