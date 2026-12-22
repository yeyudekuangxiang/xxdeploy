# 运维工具机：本机没有安装 svn / dotnet，通过 bin/ 下的转发脚本在此容器中执行
FROM ubuntu:24.04
ENV LANG=C.UTF-8 DEBIAN_FRONTEND=noninteractive DOTNET_NOLOGO=1 DOTNET_CLI_TELEMETRY_OPTOUT=1
# apt 镜像源，可用 --build-arg APT_MIRROR=http://mirrors.aliyun.com 等替换
ARG APT_MIRROR=http://repo.huaweicloud.com
RUN sed -i -E "s#https?://(ports|archive|security)\.ubuntu\.com/ubuntu(-ports)?#${APT_MIRROR}/ubuntu\2#g" /etc/apt/sources.list.d/ubuntu.sources \
 && apt-get update \
 && apt-get install -y --no-install-recommends dotnet-sdk-10.0 subversion ca-certificates \
 && rm -rf /var/lib/apt/lists/*
CMD ["sleep", "infinity"]
