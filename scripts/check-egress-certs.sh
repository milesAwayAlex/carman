#!/usr/bin/env bash
# Checks, without a cluster, that the egress proxy's authority and
# certificate, made as scripts/deploy.sh and scripts/trial.sh make them
# (scripts/egress-certs.sh), pass strict verification: openssl's
# -x509_strict, and Python's with VERIFY_X509_STRICT, the default from 3.13.
# And the way from an authority made without key identifiers: it is found,
# signed again with its own key and name, and the old one still accepts the
# new certificate. Needs openssl and python3.
set -euo pipefail
cd "$(dirname "$0")/.."
. scripts/egress-certs.sh
command -v openssl >/dev/null || { echo "check-egress-certs: openssl is not here; skipped" >&2; exit 0; }
command -v python3 >/dev/null || { echo "check-egress-certs: python3 is not here; skipped" >&2; exit 0; }

t="$(mktemp -d)"
trap 'rm -rf "$t"' EXIT
fail() { echo "check-egress-certs: $*" >&2; exit 1; }

# A TLS server with the certificate in $1 and a client that trusts the
# authority in $2, as Python's default context does from 3.13 on.
python_trusts() {
    python3 -I - "$1" "$2" <<'EOF'
import socket, ssl, sys, threading
d, ca = sys.argv[1], sys.argv[2]
srv = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
srv.load_cert_chain(d + "/tls.crt", d + "/tls.key")
ls = socket.socket()
ls.bind(("127.0.0.1", 0))
ls.listen(1)
def serve():
    c, _ = ls.accept()
    try:
        srv.wrap_socket(c, server_side=True).close()
    except Exception:
        pass
threading.Thread(target=serve, daemon=True).start()
cli = ssl.create_default_context(cafile=ca)
cli.verify_flags |= ssl.VERIFY_X509_STRICT
try:
    cli.wrap_socket(socket.create_connection(ls.getsockname()), server_hostname="api.example.test").close()
except ssl.SSLError as e:
    print(e, file=sys.stderr)
    sys.exit(1)
EOF
}

# Made as a deploy makes them.
mkdir -m 700 "$t/new"
egress_ca_make "$t/new" "egress proxy" 3650
egress_leaf_make "$t/new" "api.example.test other.example.test" 825
egress_cert_has "$t/new/ca.crt" "Subject Key Identifier" || fail "the authority has no subject key identifier"
egress_cert_has "$t/new/tls.crt" "Authority Key Identifier" || fail "the certificate has no authority key identifier"
openssl verify -x509_strict -CAfile "$t/new/ca.crt" "$t/new/tls.crt" >/dev/null || fail "openssl -x509_strict refuses the certificate"
python_trusts "$t/new" "$t/new/ca.crt" || fail "Python's strict verification refuses the certificate"

# An authority as one was made before, by an openssl that adds no key
# identifier (OpenSSL 3 is told not to; LibreSSL adds none and may not know
# "none"), and a certificate it issued.
mkdir -m 700 "$t/old"
openssl ecparam -name prime256v1 -genkey -noout -out "$t/old/ca.key"
for ski in 'subjectKeyIdentifier=none' ''; do
    printf '[req]\ndistinguished_name=dn\nx509_extensions=v3\nprompt=no\n[dn]\nCN=egress proxy\n[v3]\nbasicConstraints=critical,CA:TRUE\nkeyUsage=critical,keyCertSign\n%s\n' "$ski" > "$t/old/ca.cnf"
    openssl req -new -x509 -key "$t/old/ca.key" -out "$t/old/ca.crt" -sha256 -days 3650 -config "$t/old/ca.cnf" 2>/dev/null && break
done
! egress_cert_has "$t/old/ca.crt" "Subject Key Identifier" || fail "could not make an authority without a key identifier to start from"
printf 'subjectAltName=DNS:api.example.test\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' > "$t/old/tls.ext"
openssl ecparam -name prime256v1 -genkey -noout -out "$t/old/tls.key"
openssl req -new -key "$t/old/tls.key" -out "$t/old/tls.csr" -subj "/CN=api.example.test"
openssl x509 -req -in "$t/old/tls.csr" -CA "$t/old/ca.crt" -CAkey "$t/old/ca.key" -CAcreateserial -out "$t/old/tls.crt" -sha256 -days 825 -extfile "$t/old/tls.ext" 2>/dev/null
! python_trusts "$t/old" "$t/old/ca.crt" 2>/dev/null || fail "Python's strict verification accepts the old authority's certificate, so this check checks nothing"

# A deploy signs it again with its key and issues the certificate again.
mkdir -m 700 "$t/moved"
cp "$t/old/ca.key" "$t/old/ca.crt" "$t/moved/"
egress_ca_resign "$t/moved" "egress proxy" 3650 || fail "the authority was not signed again"
cmp -s "$t/old/ca.key" "$t/moved/ca.key" || fail "signing the authority again changed its key"
egress_cert_has "$t/moved/ca.crt" "Subject Key Identifier" || fail "the authority signed again has no subject key identifier"
egress_leaf_make "$t/moved" "api.example.test" 825
openssl verify -x509_strict -CAfile "$t/moved/ca.crt" "$t/moved/tls.crt" >/dev/null || fail "openssl -x509_strict refuses the certificate of the authority signed again"
python_trusts "$t/moved" "$t/moved/ca.crt" || fail "Python's strict verification refuses the certificate of the authority signed again"
# A pod not yet restarted trusts the old authority: all but strict Python
# accepts the new certificate there.
openssl verify -CAfile "$t/old/ca.crt" "$t/moved/tls.crt" >/dev/null || fail "the old authority does not accept the new certificate"

# Another name is not signed again under this one.
cp "$t/old/ca.crt" "$t/moved/ca.crt"
! egress_ca_resign "$t/moved" "another name" 3650 || fail "an authority was signed again under another name"
cmp -s "$t/old/ca.crt" "$t/moved/ca.crt" || fail "a refused signing changed the authority"

echo "check-egress-certs: ok"
