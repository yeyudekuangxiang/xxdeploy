# SVN 服务器：svnserve，账号密码认证，禁止匿名访问
FROM alpine:latest
RUN sed -i 's#https\?://dl-cdn.alpinelinux.org#https://mirrors.aliyun.com#g' /etc/apk/repositories \
 && apk add --no-cache subversion
COPY entrypoint.sh /entrypoint.sh
RUN chmod 755 /entrypoint.sh
EXPOSE 3690
ENTRYPOINT ["/entrypoint.sh"]
