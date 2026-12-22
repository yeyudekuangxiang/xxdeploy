# 端到端测试用的“客户 Linux 服务器”：只有 sshd、sudo、tar、rsync 等基础命令，
# systemctl/journalctl 用脚本模拟（容器内没有 systemd）。
# deploy 用私钥登录、免密 sudo；ops 用密码登录、sudo 需要输入密码（测试自动输入 sudo 密码）。
FROM alpine:latest
RUN sed -i 's#https\?://dl-cdn.alpinelinux.org#https://mirrors.aliyun.com#g' /etc/apk/repositories \
 && apk add --no-cache openssh-server rsync sudo coreutils tar findutils diffutils \
 && ssh-keygen -A \
 && adduser -D -s /bin/sh deploy && echo 'deploy:*' | chpasswd -e \
 && echo 'deploy ALL=(ALL) NOPASSWD: ALL' > /etc/sudoers.d/deploy && chmod 440 /etc/sudoers.d/deploy \
 && mkdir -p /home/deploy/.ssh /var/www/myapp/wwwroot /var/backups /etc/fakesvc /run/fakesvc /var/log/fakesvc \
 && echo v1 > /var/www/myapp/MyApp.dll \
 && echo keep > /var/www/myapp/appsettings.Production.json \
 && echo old > /var/www/myapp/wwwroot/old.js \
 && touch /etc/fakesvc/myapp.service && echo active > /run/fakesvc/myapp.service.state \
 && adduser -D -s /bin/sh ops && addgroup ops wheel && echo 'ops:Ops-Pa55 w0rd!' | chpasswd \
 && echo '%wheel ALL=(ALL:ALL) ALL' > /etc/sudoers.d/wheel && chmod 440 /etc/sudoers.d/wheel \
 && printf 'PasswordAuthentication no\nPermitRootLogin no\nMatch User ops\n    PasswordAuthentication yes\n' >> /etc/ssh/sshd_config
COPY fake-systemctl.sh /usr/local/bin/systemctl
COPY fake-journalctl.sh /usr/local/bin/journalctl
RUN chmod 755 /usr/local/bin/systemctl /usr/local/bin/journalctl
EXPOSE 22
CMD ["/usr/sbin/sshd", "-D", "-e"]
