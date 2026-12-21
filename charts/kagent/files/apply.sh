#!/bin/bash
# Creates the secrets of kagent and Agent Substrate that do not exist yet in
# the namespace, from the key material of generate.sh, in the formats of the
# installer of kagent (go/core/pkg/install of kagent). Existing secrets are
# never changed, so signing keys and passwords are not rotated.
set -euo pipefail

cd "$WORK_DIR"

exists() {
  [[ -n "$(kubectl get secret "$1" --ignore-not-found -o name)" ]]
}

# Go encodes []byte in JSON as standard base64, JWKs use base64url.
b64() {
  base64 -w0 "$1"
}

b64url() {
  base64 -w0 | tr '+/' '-_' | tr -d '='
}

# CA pools of Substrate: the pool, and the CA as a TLS key pair.
for name in $CA_POOLS; do
  if exists "$name"; then
    echo "Keeping secret $name"
    continue
  fi

  jq -cn --arg key "$(b64 "$name.key.der")" --arg cert "$(b64 "$name.crt.der")" \
    '{CAs: [{ID: "1", SigningKeyPKCS8: $key, RootCertificateDER: $cert}], ActiveForSigning: "1"}' >"$name.pool"
  kubectl create secret generic "$name" --type=kubernetes.io/tls \
    --from-file=pool="$name.pool" --from-file=tls.crt="$name.crt.pem" --from-file=tls.key="$name.key.pem"
done

# JWT authority pools of Substrate: the pool, and its public keys as a JWKS.
for name in $JWT_POOLS; do
  if exists "$name"; then
    echo "Keeping secret $name"
    continue
  fi

  jq -cn --arg key "$(b64 "$name.key.der")" \
    '{Authorities: [{ID: "1", Algorithm: "ES384", SigningKeyPKCS8: $key}], ActiveForSigning: "1"}' >"$name.pool"
  # The point is 0x04 followed by the coordinates x and y of 48 bytes each.
  x="$(tail -c 96 "$name.point" | head -c 48 | b64url)"
  y="$(tail -c 48 "$name.point" | b64url)"
  jq -cn --arg x "$x" --arg y "$y" \
    '{keys: [{kty: "EC", crv: "P-384", x: $x, y: $y, kid: "1", alg: "ES384", use: "sig"}]}' >"$name.jwks"
  kubectl create secret generic "$name" --from-file=pool="$name.pool" --from-file=jwks="$name.jwks"
done

# The root certificates of a CA pool in the namespace, as ca.crt.
for entry in $CA_CERTIFICATES; do
  name="${entry%%=*}"
  pool="${entry#*=}"
  if exists "$name"; then
    echo "Keeping secret $name"
    continue
  fi

  kubectl get secret "$pool" -o jsonpath='{.data.pool}' | base64 -d | jq -r '.CAs[].RootCertificateDER' |
    while read -r der; do
      echo "-----BEGIN CERTIFICATE-----"
      fold -w 64 <<<"$der"
      echo "-----END CERTIFICATE-----"
    done >"$name.crt"
  if [[ ! -s "$name.crt" ]]; then
    echo "CA pool $pool has no CAs" >&2
    exit 1
  fi

  kubectl create secret generic "$name" --from-file=ca.crt="$name.crt"
done

# PostgreSQL logins: the password as the basic-auth secret of a managed role of
# CloudNativePG, and the connection string that the application reads.
while read -r login; do
  field() {
    jq -r ".$1" <<<"$login"
  }

  user="$(field user)"
  login_secret="$(field loginSecret)"
  connection_secret="$(field connectionSecret.name)"
  connection_key="$(field connectionSecret.key)"

  if exists "$login_secret"; then
    echo "Keeping secret $login_secret"
  else
    kubectl create secret generic "$login_secret" --type=kubernetes.io/basic-auth \
      --from-literal=username="$user" --from-file=password="$user.password"
  fi

  if exists "$connection_secret"; then
    echo "Keeping secret $connection_secret"
    continue
  fi

  password="$(kubectl get secret "$login_secret" -o jsonpath='{.data.password}' | base64 -d)"
  printf 'postgresql://%s:%s@%s:%s/%s?sslmode=require' \
    "$user" "$password" "$(field host)" "$(field port)" "$(field database)" >"$user.uri"
  kubectl create secret generic "$connection_secret" --from-file="$connection_key=$user.uri"
done < <(jq -c '.[]' <<<"$POSTGRES_LOGINS")
