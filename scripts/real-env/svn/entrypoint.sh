#!/bin/sh
set -eu
: "${SVN_USER:?需要 SVN_USER}" "${SVN_PASSWORD:?需要 SVN_PASSWORD}"
REPO=/srv/svn/myapp
[ -d "$REPO" ] || { mkdir -p /srv/svn; svnadmin create "$REPO"; }
cat > "$REPO/conf/svnserve.conf" <<CONF
[general]
anon-access = none
auth-access = write
password-db = passwd
realm = xxdeploy-real
CONF
printf '[users]\n%s = %s\n' "$SVN_USER" "$SVN_PASSWORD" > "$REPO/conf/passwd"
chmod 600 "$REPO/conf/passwd"
echo "svnserve 已启动：svn://<host>/myapp"
exec svnserve --daemon --foreground --root /srv/svn --listen-port 3690
