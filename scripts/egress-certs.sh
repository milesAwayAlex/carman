# shellcheck shell=bash
# The egress proxy's authority and certificate, as scripts/deploy.sh and
# scripts/trial.sh make them and scripts/check-egress-certs.sh checks them.
# Sourced, not run. Each function works on files in a directory it is given.
#
# The key identifiers are named, not left to openssl's defaults: OpenSSL 3
# adds them by itself and LibreSSL (macOS) does not, and Python 3.13's
# strict verification refuses a chain without them. Only options both have.
# EGRESS_OPENSSL: the openssl to use (default: the one on the path).

egress_openssl() { "${EGRESS_OPENSSL:-openssl}" "$@"; }

# egress_ca_make DIR CN DAYS: DIR/ca.key and DIR/ca.crt.
egress_ca_make() {
    local dir="$1"
    egress_openssl ecparam -name prime256v1 -genkey -noout -out "$dir/ca.key"
    egress_ca_sign "$@"
}

# egress_ca_sign DIR CN DAYS: DIR/ca.crt made anew with DIR/ca.key.
egress_ca_sign() {
    local dir="$1" cn="$2" days="$3"
    printf '[req]\ndistinguished_name=dn\nx509_extensions=v3\nprompt=no\n[dn]\nCN=%s\n[v3]\nbasicConstraints=critical,CA:TRUE\nkeyUsage=critical,keyCertSign\nsubjectKeyIdentifier=hash\n' "$cn" > "$dir/ca.cnf" || return
    egress_openssl req -new -x509 -key "$dir/ca.key" -out "$dir/ca.crt" -sha256 -days "$days" -config "$dir/ca.cnf"
}

# egress_ca_resign DIR CN DAYS: an authority made without a subject key
# identifier, signed again with its own key and name, so that what trusts
# the old one trusts what the new one issues. Fails, leaving DIR/ca.crt as
# it was: 1 where the name would change, 2 where the signing failed or
# gave no subject key identifier. Its callers test it with ||, where set -e
# does not hold, so each step is checked here.
egress_ca_resign() {
    local dir="$1"
    cp "$dir/ca.crt" "$dir/ca.old.crt" || return 2
    if ! egress_ca_sign "$@" || ! egress_cert_has "$dir/ca.crt" "Subject Key Identifier"; then
        mv "$dir/ca.old.crt" "$dir/ca.crt"
        return 2
    fi
    if [ "$(egress_openssl x509 -in "$dir/ca.crt" -noout -subject)" != "$(egress_openssl x509 -in "$dir/ca.old.crt" -noout -subject)" ]; then
        mv "$dir/ca.old.crt" "$dir/ca.crt"
        return 1
    fi
    rm -f "$dir/ca.old.crt"
}

# egress_cert_has FILE NAME: the certificate in FILE has the extension NAME
# ("Subject Key Identifier", "Authority Key Identifier").
egress_cert_has() {
    egress_openssl x509 -in "$1" -noout -text 2>/dev/null | grep -q "X509v3 $2"
}

# egress_leaf_keeps CA LEAF: the certificate in LEAF may be served on: it
# has both key identifiers, the authority in CA issued it, and it is good
# for 30 days more.
egress_leaf_keeps() {
    egress_cert_has "$2" "Subject Key Identifier" &&
        egress_cert_has "$2" "Authority Key Identifier" &&
        egress_openssl verify -CAfile "$1" "$2" >/dev/null 2>&1 &&
        egress_openssl x509 -in "$2" -noout -checkend 2592000 >/dev/null 2>&1
}

# egress_leaf_make DIR "HOST ..." DAYS: DIR/tls.key and DIR/tls.crt for the
# hosts, issued by DIR/ca.crt and DIR/ca.key, the first host its name.
egress_leaf_make() {
    local dir="$1" hosts="$2" days="$3" alt="" host
    for host in $hosts; do alt="$alt${alt:+,}DNS:$host"; done
    printf 'subjectAltName=%s\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\nsubjectKeyIdentifier=hash\nauthorityKeyIdentifier=keyid:always\n' "$alt" > "$dir/tls.ext"
    egress_openssl ecparam -name prime256v1 -genkey -noout -out "$dir/tls.key"
    egress_openssl req -new -key "$dir/tls.key" -out "$dir/tls.csr" -subj "/CN=${hosts%% *}"
    # It says what it did on stderr; shown only when it fails.
    if ! egress_openssl x509 -req -in "$dir/tls.csr" -CA "$dir/ca.crt" -CAkey "$dir/ca.key" -CAcreateserial -out "$dir/tls.crt" -sha256 -days "$days" -extfile "$dir/tls.ext" 2>"$dir/x509.err"; then
        cat "$dir/x509.err" >&2
        return 1
    fi
}
