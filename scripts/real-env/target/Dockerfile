# 客户 Linux 服务器：systemd + sshd + journald + ASP.NET Core 运行时，不安装任何 Agent。
# 演练环境允许 deploy 用户密码登录（密码由 up.sh 启动时随机生成），用于验证 xxdeploy 的密码登录。
FROM ubuntu:24.04
ENV container=docker LANG=C.UTF-8 DEBIAN_FRONTEND=noninteractive
# apt 镜像源，可用 --build-arg APT_MIRROR=http://mirrors.aliyun.com 等替换
ARG APT_MIRROR=http://repo.huaweicloud.com
RUN sed -i -E "s#https?://(ports|archive|security)\.ubuntu\.com/ubuntu(-ports)?#${APT_MIRROR}/ubuntu\2#g" /etc/apt/sources.list.d/ubuntu.sources \
 && apt-get update \
 && apt-get install -y --no-install-recommends systemd systemd-sysv dbus openssh-server sudo rsync curl ca-certificates aspnetcore-runtime-10.0 \
 && rm -rf /var/lib/apt/lists/*
# 容器里用不到的系统单元
RUN systemctl mask systemd-udevd.service systemd-udevd-control.socket systemd-udevd-kernel.socket \
      systemd-modules-load.service sys-kernel-config.mount sys-kernel-debug.mount sys-kernel-tracing.mount \
      getty.target console-getty.service systemd-firstboot.service \
 && (systemctl disable ssh.socket || true) && systemctl enable ssh.service
# deploy：发布用户，可读 journal；myapp：服务运行用户
RUN useradd -m -s /bin/bash deploy && usermod -aG systemd-journal deploy \
 && install -d -m 700 -o deploy -g deploy /home/deploy/.ssh \
 && useradd -r -s /usr/sbin/nologin myapp \
 && install -d -m 755 /var/www/myapp /var/backups \
 && printf '{\n  "Customer": "ACME Intranet"\n}\n' > /var/www/myapp/appsettings.Production.json \
 && printf 'PasswordAuthentication yes\nKbdInteractiveAuthentication no\nPermitRootLogin no\n' > /etc/ssh/sshd_config.d/xxreal.conf
COPY sudoers-deploy /etc/sudoers.d/deploy
COPY myapp.service /etc/systemd/system/myapp.service
RUN chmod 440 /etc/sudoers.d/deploy && visudo -c && systemctl enable myapp.service
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
