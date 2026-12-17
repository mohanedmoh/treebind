#!/usr/bin/env bash
# Checks that the agent image can run Git and ssh with the settings of the sync pod: a
# read-only root filesystem, no capabilities and no privilege escalation. First as the user
# the image names, then as a user ID the image does not know, as a platform such as
# OpenShift gives the pod one, with group 0, with the passwd file that the operator adds
# with AGENT_ARBITRARY_USER_ID=true (docs/adr/0042). In the end it signs a commit (docs/adr/0075) and verifies the commits
# that it pulls, signed with SSH (docs/adr/0076) and with OpenPGP (docs/adr/0077).
#
# Usage: hack/check-agent-image.sh <image>
#
# The image has to be in the local Docker. `make check-agent-image` builds it with
# ko and runs this. MIN_GIT is the oldest Git the image may carry; raise it when
# Git ships a security release, so that a base image with an older Git fails here.
#
# The second part starts a throwaway ssh server from SSHD_IMAGE, which installs OpenSSH,
# Git and GnuPG from the network.
set -euo pipefail

image="${1:?usage: check-agent-image.sh <image>}"
min_git="${MIN_GIT:-2.50.1}"
sshd_image="${SSHD_IMAGE:-alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f}"

fail() {
  echo "FAIL: $*" >&2
  exit 1
}

# The pod runs the image's own user, with runAsNonRoot.
user="$(docker image inspect "$image" --format '{{.Config.User}}')"
[[ "$user" =~ ^[1-9][0-9]*(:[0-9]+)?$ ]] || fail "the image runs as '$user', not as a numeric non-root user"

entrypoint="$(docker image inspect "$image" --format '{{json .Config.Entrypoint}}')"
[ "$entrypoint" = '["/ko-app/agent"]' ] || fail "the entrypoint is $entrypoint, not the agent"

run=(docker run --rm --read-only --tmpfs /tmp --cap-drop ALL --security-opt no-new-privileges)

version="$("${run[@]}" --entrypoint git "$image" --version | awk '{print $3}')" || fail "git does not run"
oldest="$(printf '%s\n%s\n' "$min_git" "$version" | sort -V | head -n 1)"
[ "$oldest" = "$min_git" ] || fail "git $version is older than $min_git"

out="$("${run[@]}" --entrypoint ssh "$image" -V 2>&1)" || fail "ssh does not run: $out"
# ssh looks the user up in the passwd file and refuses to run without an entry.
out="$("${run[@]}" --entrypoint ssh "$image" -G localhost 2>&1 > /dev/null)" ||
  fail "ssh -G failed. It needs a passwd entry for the user $user in the image: $out"

"${run[@]}" --entrypoint sh "$image" -c \
  'cd /tmp && git init -q repo && cd repo && git -c user.name=check -c user.email=check@example.com commit -q --allow-empty -m check' ||
  fail "git cannot create a repository and a commit on a read-only root filesystem with a writable /tmp"

echo "ok: $image runs as $user with git $version and ssh, on a read-only root filesystem"

# A user ID that the image has no entry for, from 100000 up, and group 0.
uid=$((100000 + ((RANDOM << 15) | RANDOM)))
names="treebind-check-$$"
network="$names" sshd="$names-sshd" agent="$names-agent"
keys="$names-keys" claim="$names-claim"
# Docker mounts a subpath of a volume only when it is a directory, so the volume of the passwd
# file is a directory of the host, writable by anyone as an emptyDir is.
passwd="$(mktemp -d)"
cleanup() {
  docker rm -f "$sshd" "$agent" > /dev/null 2>&1 || true
  docker volume rm "$keys" "$claim" > /dev/null 2>&1 || true
  docker network rm "$network" > /dev/null 2>&1 || true
  rm -rf "$passwd"
}
trap cleanup EXIT
chmod 0777 "$passwd"
docker network create "$network" > /dev/null
docker volume create "$keys" > /dev/null
docker volume create "$claim" > /dev/null

# The sync pod as the operator makes it with AGENT_ARBITRARY_USER_ID=true
# (internal/controller/passwd.go), as the user uid, in the working directory /.
pod=(--read-only --cap-drop ALL --security-opt no-new-privileges --user "$uid:0" --network "$network" -w /)
passwd_mount=(-v "$passwd/passwd:/etc/passwd:ro")

out="$(docker run --rm "${pod[@]}" --entrypoint ssh "$image" -G localhost 2>&1 > /dev/null)" &&
  fail "ssh -G ran as uid $uid without a passwd entry, so this check proves nothing"
case "$out" in
  *"No user exists for uid $uid"*) ;;
  *) fail "ssh -G as uid $uid failed for another reason than the passwd entry: $out" ;;
esac

# The server, with a key for the agent, its own host key and a repository with a commit. The
# key is root's and 0444, as the kubelet mounts a Secret with the mode the operator gives it.
# The claim is writable by anyone.
docker run -d --name "$sshd" --network "$network" -v "$keys:/keys" -v "$claim:/claim" \
  "$sshd_image" sh -ec '
    chmod 0777 /claim
    for try in 1 2 3 4; do apk add --no-cache --quiet openssh-server git openssl gnupg && break; [ "$try" = 4 ] && exit 1; sleep 10; done
    adduser -D -h /home/git -s /bin/sh git
    sed -i "s/^git:!:/git:*:/" /etc/shadow
    ssh-keygen -q -t ed25519 -N "" -C check -f /keys/id_ed25519
    chmod 0444 /keys/id_ed25519
    mkdir -p /home/git/.ssh
    cp /keys/id_ed25519.pub /home/git/.ssh/authorized_keys
    chmod 700 /home/git/.ssh
    chmod 600 /home/git/.ssh/authorized_keys
    ssh-keygen -A
    echo "['"$sshd"']:2222 $(cut -d" " -f1,2 /etc/ssh/ssh_host_ed25519_key.pub)" > /keys/known_hosts
    git init -q --bare --initial-branch=main /srv/check.git
    git clone -q /srv/check.git /tmp/seed
    cd /tmp/seed
    echo check > check.txt
    git add check.txt
    git -c user.name=check -c user.email=check@example.com commit -q -m check
    git push -q origin main
    chown -R git:git /home/git /srv
    openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=check -addext subjectAltName=DNS:'"$sshd"' \
      -keyout /tmp/tls.key -out /tmp/tls.crt 2> /dev/null
    cp /tmp/tls.crt /keys/server.pem
    echo "not a certificate" > /keys/garbage.pem
    openssl s_server -quiet -www -accept 8443 -cert /tmp/tls.crt -key /tmp/tls.key < /dev/null > /dev/null 2>&1 &
    touch /ready
    exec /usr/sbin/sshd -D -e -p 2222 -o PasswordAuthentication=no -o AuthenticationMethods=publickey' > /dev/null
for _ in $(seq 120); do
  docker exec "$sshd" test -f /ready 2> /dev/null && break
  docker inspect -f '{{.State.Running}}' "$sshd" 2> /dev/null | grep -q true ||
    fail "the ssh server did not start: $(docker logs "$sshd" 2>&1 | tail -n 20)"
  sleep 1
done
docker exec "$sshd" test -f /ready || fail "the ssh server is not ready after 120 seconds"

# The init container writes the passwd file into the volume, and the sync container sees it at
# /etc/passwd.
out="$(docker run --rm "${pod[@]}" -v "$passwd:/run/treebind" "$image" write-passwd /run/treebind/passwd 2>&1)" ||
  fail "the agent cannot write the passwd file as uid $uid: $out"
out="$(docker run --rm "${pod[@]}" "${passwd_mount[@]}" --entrypoint ssh "$image" -G localhost 2>&1 > /dev/null)" ||
  fail "ssh -G failed as uid $uid with the passwd file of the init container: $out"

# The agent clones the repository over ssh, with nothing writable but the claim: no /tmp and no
# home directory.
docker run -d --name "$agent" "${pod[@]}" "${passwd_mount[@]}" \
  -v "$keys:/etc/treebind/ssh:ro" -v "$claim:/work" \
  -e TREEBIND_NAME=check -e TREEBIND_NAMESPACE=check -e TREEBIND_POD_NAME=check-sync-0 \
  -e TREEBIND_MOUNT_PATH=/work -e TREEBIND_SYNC_DIRECTION=pull \
  -e "TREEBIND_REPO_URL=ssh://git@$sshd:2222/srv/check.git" -e TREEBIND_REPO_BRANCH=main \
  -e TREEBIND_SSH_KEY_FILE=/etc/treebind/ssh/id_ed25519 -e TREEBIND_KNOWN_HOSTS_FILE=/etc/treebind/ssh/known_hosts \
  -e TREEBIND_STATUS_ADDR=:8080 -e TREEBIND_STATUS_ISSUER=https://kubernetes.default.svc \
  -e TREEBIND_STATUS_AUDIENCE=treebind.example.org/check/check \
  -e TREEBIND_STATUS_SUBJECT=system:serviceaccount:treebind-system:treebind-controller-manager \
  "$image" > /dev/null
for _ in $(seq 60); do
  logs="$(docker logs "$agent" 2>&1)"
  case "$logs" in
    *"check=Checkout outcome=Passed"*) break ;;
    *"check=Checkout outcome=Failed"*) fail "the agent cannot clone over ssh as uid $uid: $logs" ;;
  esac
  sleep 1
done
case "$logs" in
  *"check=Checkout outcome=Passed"*) ;;
  *) fail "the agent did not clone over ssh as uid $uid within 60 seconds: $logs" ;;
esac
docker exec "$sshd" ls /claim/check.txt > /dev/null 2>&1 || fail "the clone has no check.txt in the claim"

echo "ok: $image runs as uid $uid and group 0 with the passwd file of its init container, and clones over ssh"

# The agent reads its reasons for a refused host key from the words of the ssh of its image (docs/adr/0056), which an
# update of the base image can change: a known hosts file with another key than the server's, and one with no line for it.
docker rm -f "$agent" > /dev/null
fingerprint="$(docker exec "$sshd" ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub | awk '{print $2}')"
docker exec "$sshd" sh -ec '
  ssh-keygen -q -t ed25519 -N "" -C other -f /tmp/other
  echo "['"$sshd"']:2222 $(cut -d" " -f1,2 /tmp/other.pub)" > /keys/known_hosts.HostKeyMismatch
  : > /keys/known_hosts.HostKeyUnknown'
for reason in HostKeyMismatch HostKeyUnknown; do
  docker run -d --name "$agent" "${pod[@]}" "${passwd_mount[@]}" \
    -v "$keys:/etc/treebind/ssh:ro" --tmpfs /work:mode=1777 \
    -e TREEBIND_NAME=check -e TREEBIND_NAMESPACE=check -e TREEBIND_POD_NAME=check-sync-0 \
    -e TREEBIND_MOUNT_PATH=/work -e TREEBIND_SYNC_DIRECTION=pull \
    -e "TREEBIND_REPO_URL=ssh://git@$sshd:2222/srv/check.git" -e TREEBIND_REPO_BRANCH=main \
    -e TREEBIND_SSH_KEY_FILE=/etc/treebind/ssh/id_ed25519 \
    -e "TREEBIND_KNOWN_HOSTS_FILE=/etc/treebind/ssh/known_hosts.$reason" \
    -e TREEBIND_STATUS_ADDR=:8080 -e TREEBIND_STATUS_ISSUER=https://kubernetes.default.svc \
    -e TREEBIND_STATUS_AUDIENCE=treebind.example.org/check/check \
    -e TREEBIND_STATUS_SUBJECT=system:serviceaccount:treebind-system:treebind-controller-manager \
    "$image" > /dev/null
  line=""
  for _ in $(seq 60); do
    line="$(docker logs "$agent" 2>&1 | grep -m 1 'check=Checkout outcome=')" && break
    sleep 1
  done
  case "$line" in
    *"outcome=Failed reason=$reason "*) ;;
    *) fail "a host key that the known hosts do not have is not reported as $reason: $(docker logs "$agent" 2>&1 | tail -n 5)" ;;
  esac
  # ssh says the fingerprint of the key that it offered for a changed key only.
  if [ "$reason" = HostKeyMismatch ]; then
    case "$line" in
      *"offered a key of type ED25519 with the fingerprint $fingerprint,"*) ;;
      *) fail "the log of $reason does not name the fingerprint $fingerprint of the server's key: $line" ;;
    esac
  fi
  docker rm -f "$agent" > /dev/null
done

echo "ok: $image reports a changed and an unknown host key with their own reasons"

# It reads its reason for a certificate that it refuses from the words of the libcurl of its image (docs/adr/0071),
# which an update of the base image can change: the certificate of the server above is of no authority that it knows.
docker run -d --name "$agent" "${pod[@]}" "${passwd_mount[@]}" --tmpfs /work:mode=1777 \
  -e TREEBIND_NAME=check -e TREEBIND_NAMESPACE=check -e TREEBIND_POD_NAME=check-sync-0 \
  -e TREEBIND_MOUNT_PATH=/work -e TREEBIND_SYNC_DIRECTION=pull \
  -e "TREEBIND_REPO_URL=https://$sshd:8443/check.git" -e TREEBIND_REPO_BRANCH=main \
  -e TREEBIND_STATUS_ADDR=:8080 -e TREEBIND_STATUS_ISSUER=https://kubernetes.default.svc \
  -e TREEBIND_STATUS_AUDIENCE=treebind.example.org/check/check \
  -e TREEBIND_STATUS_SUBJECT=system:serviceaccount:treebind-system:treebind-controller-manager \
  "$image" > /dev/null
line=""
for _ in $(seq 60); do
  line="$(docker logs "$agent" 2>&1 | grep -m 1 'check=Checkout outcome=')" && break
  sleep 1
done
case "$line" in
  *"outcome=Failed reason=CertificateNotTrusted "*) ;;
  *) fail "a certificate of an unknown authority is not reported as CertificateNotTrusted: $(docker logs "$agent" 2>&1 | tail -n 5)" ;;
esac
docker rm -f "$agent" > /dev/null

echo "ok: $image reports a certificate that it does not trust with its own reason"

# A file of certificate authorities is used in place of the system's (docs/adr/0071). With the certificate of the server
# above as that file it verifies, and the server then answers as no Git server does. A file that libcurl cannot read as
# certificates has words of its own.
for ca in server.pem garbage.pem; do
  docker run -d --name "$agent" "${pod[@]}" "${passwd_mount[@]}" --tmpfs /work:mode=1777 \
    -v "$keys:/etc/treebind/ca:ro" -e "TREEBIND_CA_BUNDLE_FILE=/etc/treebind/ca/$ca" \
    -e TREEBIND_NAME=check -e TREEBIND_NAMESPACE=check -e TREEBIND_POD_NAME=check-sync-0 \
    -e TREEBIND_MOUNT_PATH=/work -e TREEBIND_SYNC_DIRECTION=pull \
    -e "TREEBIND_REPO_URL=https://$sshd:8443/check.git" -e TREEBIND_REPO_BRANCH=main \
    -e TREEBIND_STATUS_ADDR=:8080 -e TREEBIND_STATUS_ISSUER=https://kubernetes.default.svc \
    -e TREEBIND_STATUS_AUDIENCE=treebind.example.org/check/check \
    -e TREEBIND_STATUS_SUBJECT=system:serviceaccount:treebind-system:treebind-controller-manager \
    "$image" > /dev/null
  line=""
  for _ in $(seq 60); do
    line="$(docker logs "$agent" 2>&1 | grep -m 1 'check=Checkout outcome=')" && break
    sleep 1
  done
  case "$ca $line" in
    "server.pem "*"reason=CertificateNotTrusted "*) fail "the certificate of the given authority is not trusted: $line" ;;
    "server.pem "*"outcome=Failed reason="*) ;;
    "garbage.pem "*"outcome=Failed reason=CertificateNotTrusted "*"holds no certificate that Git can read"*) ;;
    *) fail "the agent with the authorities of $ca: $(docker logs "$agent" 2>&1 | tail -n 5)" ;;
  esac
  docker rm -f "$agent" > /dev/null
done

echo "ok: $image takes the certificate authorities that it is given"

# With spec.commit.signing the agent signs what it pushes, with the ssh-keygen of its image (docs/adr/0075), which needs the
# user in the passwd file and a directory to write in: the sync pod has a volume of its own at /tmp. A file that appears in
# the claim of a two-way sync is committed and pushed, and the server verifies the signature of the commit.
docker exec "$sshd" sh -ec '
  ssh-keygen -q -t ed25519 -N "" -C signing -f /keys/signing
  chmod 0444 /keys/signing
  echo "check@example.com $(cut -d" " -f1,2 /keys/signing.pub)" > /tmp/allowed_signers
  chmod 0644 /tmp/allowed_signers'
docker run -d --name "$agent" "${pod[@]}" "${passwd_mount[@]}" --tmpfs /work:mode=1777 --tmpfs /tmp:mode=1777,size=16m \
  -v "$keys:/etc/treebind/ssh:ro" -v "$keys:/etc/treebind/signing:ro" \
  -e TREEBIND_NAME=check -e TREEBIND_NAMESPACE=check -e TREEBIND_POD_NAME=check-sync-0 \
  -e TREEBIND_MOUNT_PATH=/work -e TREEBIND_SYNC_DIRECTION=bidirectional \
  -e TREEBIND_SYNC_INTERVAL=1s -e TREEBIND_SYNC_SETTLE_TIME=1s \
  -e "TREEBIND_REPO_URL=ssh://git@$sshd:2222/srv/check.git" -e TREEBIND_REPO_BRANCH=main \
  -e TREEBIND_SSH_KEY_FILE=/etc/treebind/ssh/id_ed25519 -e TREEBIND_KNOWN_HOSTS_FILE=/etc/treebind/ssh/known_hosts \
  -e TREEBIND_COMMIT_SIGNING_KEY_FILE=/etc/treebind/signing/signing \
  -e TREEBIND_STATUS_ADDR=:8080 -e TREEBIND_STATUS_ISSUER=https://kubernetes.default.svc \
  -e TREEBIND_STATUS_AUDIENCE=treebind.example.org/check/check \
  -e TREEBIND_STATUS_SUBJECT=system:serviceaccount:treebind-system:treebind-controller-manager \
  "$image" > /dev/null
for _ in $(seq 60); do
  logs="$(docker logs "$agent" 2>&1)"
  case "$logs" in
    *"check=Checkout outcome="*) break ;;
  esac
  sleep 1
done
docker exec "$agent" sh -c 'echo signed > /work/signed.txt' || fail "a file cannot be written in the claim: $(docker logs "$agent" 2>&1 | tail -n 5)"
pushed=(docker exec -u git "$sshd" git --git-dir=/srv/check.git)
for _ in $(seq 60); do
  "${pushed[@]}" cat-file -e main:signed.txt 2> /dev/null && break
  sleep 1
done
"${pushed[@]}" cat-file -e main:signed.txt 2> /dev/null ||
  fail "the agent that signs did not push within 60 seconds: $(docker logs "$agent" 2>&1 | tail -n 10)"
"${pushed[@]}" -c gpg.format=ssh -c gpg.ssh.allowedSignersFile=/tmp/allowed_signers verify-commit main > /dev/null 2>&1 ||
  fail "the commit that the agent pushed is not signed with the key: $(docker logs "$agent" 2>&1 | tail -n 10)"
docker rm -f "$agent" > /dev/null

echo "ok: $image signs the commits that it pushes, as uid $uid on a read-only root filesystem with a writable /tmp"

# With spec.repository.verification the agent applies a pulled update only when a listed key signed its commit, with the ssh-keygen
# of its image (docs/adr/0076), which needs the user in the passwd file and a directory to write in, as for a signature. A Treebind
# that only pulls has both: the server holds a commit that the listed key signed, which the checkout applies, and then one that
# another key signed, which it does not, and the log says VerificationFailed. Without the variable the second one is applied.
docker exec "$sshd" sh -ec '
  find /claim -mindepth 1 -delete
  ssh-keygen -q -t ed25519 -N "" -C other -f /keys/other
  echo "check@example.com $(cut -d" " -f1,2 /keys/signing.pub)" > /keys/allowed_signers
  chmod 0644 /keys/allowed_signers
  install -o git -g git -m 0600 /keys/signing /home/git/listed-key
  install -o git -g git -m 0600 /keys/other /home/git/other-key'
signed_commit() { # signed_commit <key> <file>: a commit of the file, signed with the key, on the branch of the server
  docker exec -u git "$sshd" sh -ec '
    rm -rf /tmp/verify && git clone -q /srv/check.git /tmp/verify && cd /tmp/verify
    echo "$2" > "$2.txt" && git add "$2.txt"
    git -c user.name=check -c user.email=check@example.com -c gpg.format=ssh -c "user.signingkey=/home/git/$1-key" commit -q -S -m "$2"
    git push -q origin main' sh "$1" "$2"
}
signed_commit listed listed
verifying=(docker run -d --name "$agent" "${pod[@]}" "${passwd_mount[@]}" --tmpfs /tmp:mode=1777,size=16m
  -v "$keys:/etc/treebind/ssh:ro" -v "$keys:/etc/treebind/verify:ro" -v "$claim:/work"
  -e TREEBIND_NAME=check -e TREEBIND_NAMESPACE=check -e TREEBIND_POD_NAME=check-sync-0
  -e TREEBIND_MOUNT_PATH=/work -e TREEBIND_SYNC_DIRECTION=pull
  -e TREEBIND_SYNC_INTERVAL=1s -e TREEBIND_SYNC_SETTLE_TIME=1s
  -e "TREEBIND_REPO_URL=ssh://git@$sshd:2222/srv/check.git" -e TREEBIND_REPO_BRANCH=main
  -e TREEBIND_SSH_KEY_FILE=/etc/treebind/ssh/id_ed25519 -e TREEBIND_KNOWN_HOSTS_FILE=/etc/treebind/ssh/known_hosts
  -e TREEBIND_STATUS_ADDR=:8080 -e TREEBIND_STATUS_ISSUER=https://kubernetes.default.svc
  -e TREEBIND_STATUS_AUDIENCE=treebind.example.org/check/check
  -e TREEBIND_STATUS_SUBJECT=system:serviceaccount:treebind-system:treebind-controller-manager)
"${verifying[@]}" -e TREEBIND_VERIFY_ALLOWED_SIGNERS_FILE=/etc/treebind/verify/allowed_signers "$image" > /dev/null
for _ in $(seq 60); do
  logs="$(docker logs "$agent" 2>&1)"
  case "$logs" in
    *"check=Checkout outcome=Passed"*) break ;;
    *"check=Checkout outcome=Failed"*) fail "the agent did not apply a commit that a listed key signed, as uid $uid: $logs" ;;
  esac
  sleep 1
done
docker exec "$sshd" test -f /claim/listed.txt || fail "the commit that a listed key signed is not in the claim: $(docker logs "$agent" 2>&1 | tail -n 10)"
signed_commit other other
for _ in $(seq 60); do
  logs="$(docker logs "$agent" 2>&1)"
  case "$logs" in
    *"reason=VerificationFailed"*) break ;;
  esac
  sleep 1
done
case "$logs" in
  *"reason=VerificationFailed"*) ;;
  *) fail "the agent did not refuse a commit that a key that is not listed signed, within 60 seconds: $logs" ;;
esac
docker exec "$sshd" test -f /claim/other.txt && fail "the commit that a key that is not listed signed is in the claim"
docker rm -f "$agent" > /dev/null
"${verifying[@]}" "$image" > /dev/null
for _ in $(seq 60); do
  docker exec "$sshd" test -f /claim/other.txt 2> /dev/null && break
  sleep 1
done
docker exec "$sshd" test -f /claim/other.txt ||
  fail "the agent without the file of signers did not apply the commit within 60 seconds: $(docker logs "$agent" 2>&1 | tail -n 10)"
docker rm -f "$agent" > /dev/null

echo "ok: $image applies only the commits that a listed key signed, as uid $uid on a read-only root filesystem with a writable /tmp"

# With openPGPKeysConfigMapRef the agent does the same for OpenPGP signatures, with the gpg of its image (docs/adr/0077), which needs
# a directory to write in and no program of its own beside it. The file lists a key and a key that expired in 2021: the commit of the
# listed key is applied, that of a key that is not listed is not, and that of the expired key is not. Without the variable the last
# one is applied.
docker exec "$sshd" sh -ec 'find /claim -mindepth 1 -delete'
docker exec -u git "$sshd" sh -ec '
  for key in listed:never other:never expired:1y; do
    name="${key%:*}" at=""
    [ "$name" != expired ] || at="--faked-system-time 20200101T000000!"
    mkdir -m 700 "/tmp/gpg-$name"
    gpg --homedir "/tmp/gpg-$name" $at --batch --quiet --pinentry-mode loopback --passphrase "" \
      --quick-gen-key "$name <$name@example.com>" ed25519 sign "${key#*:}"
    printf "#!/bin/sh\nexec gpg --homedir /tmp/gpg-%s %s \"\$@\"\n" "$name" "$at" > "/tmp/sign-$name"
    chmod 0755 "/tmp/sign-$name"
  done'
for name in listed expired; do
  docker exec -u git "$sshd" gpg --homedir "/tmp/gpg-$name" --armor --export
done | docker exec -i "$sshd" sh -c 'cat > /keys/openpgp.asc && chmod 0644 /keys/openpgp.asc'
pgp_signed_commit() { # pgp_signed_commit <name>: a commit of a file, signed with the OpenPGP key of the name, on the branch of the server
  docker exec -u git "$sshd" sh -ec '
    rm -rf /tmp/verify && git clone -q /srv/check.git /tmp/verify && cd /tmp/verify
    echo "$1" > "pgp-$1.txt" && git add "pgp-$1.txt"
    git -c user.name=check -c user.email=check@example.com -c gpg.program="/tmp/sign-$1" -c "user.signingkey=$1@example.com" commit -q -S -m "$1"
    git push -q origin main' sh "$1"
}
refused() { # refused <words>: waits for the log of the agent to refuse an update with the words
  for _ in $(seq 60); do
    logs="$(docker logs "$agent" 2>&1)"
    case "$logs" in
      *"reason=VerificationFailed"*"$1"*) return ;;
    esac
    sleep 1
  done
  fail "the agent did not refuse a commit with \"$1\" within 60 seconds: $logs"
}
pgp_signed_commit listed
"${verifying[@]}" -e TREEBIND_VERIFY_OPENPGP_KEYS_FILE=/etc/treebind/verify/openpgp.asc "$image" > /dev/null
for _ in $(seq 60); do
  logs="$(docker logs "$agent" 2>&1)"
  case "$logs" in
    *"check=Checkout outcome=Passed"*) break ;;
    *"check=Checkout outcome=Failed"*) fail "the agent did not apply a commit that a listed OpenPGP key signed, as uid $uid: $logs" ;;
  esac
  sleep 1
done
docker exec "$sshd" test -f /claim/pgp-listed.txt ||
  fail "the commit that a listed OpenPGP key signed is not in the claim: $(docker logs "$agent" 2>&1 | tail -n 10)"
pgp_signed_commit other
refused "which the file of OpenPGP public keys does not list"
docker exec "$sshd" test -f /claim/pgp-other.txt && fail "the commit that an OpenPGP key that is not listed signed is in the claim"
pgp_signed_commit expired
refused "which has expired"
docker exec "$sshd" test -f /claim/pgp-expired.txt && fail "the commit that an expired OpenPGP key signed is in the claim"
docker rm -f "$agent" > /dev/null
"${verifying[@]}" "$image" > /dev/null
for _ in $(seq 60); do
  docker exec "$sshd" test -f /claim/pgp-expired.txt 2> /dev/null && break
  sleep 1
done
docker exec "$sshd" test -f /claim/pgp-expired.txt ||
  fail "the agent without the file of keys did not apply the commit within 60 seconds: $(docker logs "$agent" 2>&1 | tail -n 10)"
docker rm -f "$agent" > /dev/null

echo "ok: $image applies only the commits that a listed OpenPGP key signed, and none of an expired one"
