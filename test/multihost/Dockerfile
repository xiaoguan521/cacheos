# 多主机演练用的"被管主机"镜像：带 systemd 的 Ubuntu 24.04，装好已发布的数据面 DEB，
# 并带上 agent / wrapper 二进制与安装脚本。每个容器有自己的文件系统、IP 和 systemd，
# 在控制台看来就是一台独立主机（不是物理机：内核、时钟、/proc/sys/kernel/random/boot_id 与运行器共享）。
FROM ubuntu:24.04
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update -qq \
 && apt-get install -y -qq --no-install-recommends systemd systemd-sysv dbus sudo curl ca-certificates jq iproute2 procps acl \
 && rm -rf /var/lib/apt/lists/* \
 && rm -f /lib/systemd/system/multi-user.target.wants/* /etc/systemd/system/*.wants/* \
          /lib/systemd/system/local-fs.target.wants/* /lib/systemd/system/sockets.target.wants/*udev* \
          /lib/systemd/system/sockets.target.wants/*initctl* /lib/systemd/system/basic.target.wants/* \
          /lib/systemd/system/anaconda.target.wants/*
COPY sycache.deb /tmp/sycache.deb
RUN apt-get update -qq && apt-get install -y -qq /tmp/sycache.deb >/dev/null && rm -rf /tmp/sycache.deb /var/lib/apt/lists/*
COPY opt/cacheos /opt/cacheos
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
