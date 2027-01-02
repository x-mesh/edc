**English** | [한국어](host.ko.md) · [Back to README](../README.md)

# Host inspection

[Host information](#host-information) · [Host audit (Linux and macOS)](#host-audit-linux-and-macos) · [Service view (Linux)](#service-view-linux) · [Container view (Linux and macOS)](#container-view-linux-and-macos) · [Recent host changes (Linux)](#recent-host-changes-linux) · [Kernel and systemd events (Linux)](#kernel-and-systemd-events-linux) · [Current scope](#current-scope) · [Listening ports](#listening-ports)

## Host information

`edc info` gets the public IP by default. It sends one DNS query for `o-o.myaddr.l.google.com` to `ns1.google.com` over IPv4. `-v` also asks ipinfo.io for the provider, the city, the region, the country, and the time zone. A lookup stops after 3 seconds, and its line disappears. Use `--public=false` to skip the lookups, `--timeout` to change the limit, and `-v` to print the cause of a failure. If a network blocks DNS to external servers, the default output has no public IP.

To see only some sections, give their names: `system`, `network`, `disk`, `memory`, `process`, `listen`, and `limits`. For example, `edc info network` shows only the network section, and `edc info network disk` shows two sections. A section shows the `-v` details by default, because you chose it to look at it closely. Use `-v=false` for the short form. With the network section, the details include the ipinfo.io lookup, so use `--public=false` to skip it. The output has no banner, and the sections are in the order of the full output. edc collects only the data of the sections that you give, so `edc info network` does not scan the disks or the processes. The `system` section also shows the diagnostic support. With `-v`, the system section also shows the boot time and the time zone. On Linux, it shows the CPU topology (sockets, cores, threads, NUMA nodes, and VT-x or AMD-V), the cpufreq governor and driver, the BIOS version and date, the active security module (SELinux or AppArmor), and the kernel taint flags. A taint flag that shows a kernel problem, such as a machine check, an oops, a warning, or a soft lockup, has the warning color. A bit that edc does not know shows as its number, because some distributions add their own bits. `limits` shows `Unsupported` on macOS. An unknown name exits with 2.

`edc info` also shows memory status, a process snapshot, and diagnostic support.

The default output groups related values on one line. Use `-v` for kernel details, the memory calculation basis, shared-page notes, and the Python version. A shim such as pyenv can make the Python check take several hundred milliseconds, so the default output skips it.

On Linux, used memory is `MemTotal - MemAvailable`. Cache counters include `Cached`, `Buffers`, and reclaimable slab when present.

On macOS, available memory is an estimate from free and inactive Mach pages. File-backed memory and physical compression appear separately.

Memory detail counters can overlap. They do not measure memory pressure and must not be added together.

The process snapshot shows observed process and thread counts, plus the three processes with the highest RSS. Thread counts show coverage.

`edc info` also shows these signals by default. It reads them from files, syscalls, and sysctl, and runs no external command.

- `Platform`: the DMI vendor and product, for example `Amazon EC2 m5.large`. On Oracle Cloud, it adds `Oracle Cloud` from the chassis asset tag. On Linux, it adds `virtual machine` if the CPU reports a hypervisor or the DMI names QEMU or a virtual machine. It also adds the container runtime if it finds a marker. On macOS, it shows the model identifier.
- `Clock` (Linux): the kernel time synchronization state from `adjtimex`. It does not show an offset. The kernel error values are bounds that only grow between updates, not the real offset.
- `DNS`: the nameservers and search domains in `/etc/resolv.conf`. If the file points to the systemd-resolved stub, edc shows the upstream servers.
- `Pressure` and `OOM kills since boot` (Linux): PSI some avg10 for CPU, memory, and I/O, and the `oom_kill` counter in `/proc/vmstat`.
- A disk line ends with `(read-only)` or `(inodes N%)` if the mount is read-only or inode use is 80% or more. On macOS, the sealed system volume is read-only by design, so edc does not mark it.
- On Linux, a disk line also ends with `(deleted-open 12.0 GB in 3 files, java)` if a process still holds a file that was deleted. `du` does not see this space, but `df` counts it, and the file system frees it only when the last process closes the file. edc reads `/proc/<pid>/fd`, counts each inode once, and names the process that holds the largest file. `-v` lists the five largest files with the PID, the process, and the path. Without root, edc cannot read the files of other users, so the value is a lower bound and shows `≥`. edc stops after 200000 file descriptors.

Each Local IP line shows the link speed of the interface, for example `10 Gb/s`. On Linux, a NIC or a bond shows its own speed. A bridge or a VLAN does not report the speed of its uplink, so edc follows its `lower_*` links to a bond or a NIC, for example `2 Gb/s via bond0`. VM taps, veth, and vxlan show no speed. On macOS, edc reads the speed of Ethernet ports with the `SIOCGIFMEDIA` ioctl. Wi-Fi shows no speed.

`-v` adds the system-wide open files, the IPv6 default route (Linux), the MTU, MAC, link speed and duplex, and IPv6 addresses of each interface, and the options of each mount. It lists only interfaces with an IPv4 address or a non-link-local IPv6 address. On Linux, it also lists a NIC with no address if the link is up and the NIC is not in a bond, a bridge, or a VLAN. That line ends with `no address`. On Linux, `-v` also lists each bond with its mode and speed, and under it the speed of each slave. In active-backup mode, each slave also shows `active` or `backup`. A slave with an MII status other than `up` shows that status.

For each mount, `-v` adds the filesystem type (macOS and Linux) and the inode use to the Device line. The inode use is a percentage with the used and total counts, for example `inodes 2.1% (21/1000)`. On Linux, a Physical Disks block follows the mounts. It shows each disk with its size, `SSD` or `HDD`, and model, and the mounts on that disk through partitions, LVM, and multipath. `SSD` and `HDD` come from the kernel rotational flag. For a virtual disk of a RAID controller, the controller sets that flag, so it can differ from the real media. Optical drives are not listed. With root, an NVMe disk also shows a health line from its SMART/Health log: the wear, the available spare, the temperature, the data written, the power-on hours, and the media errors. These are the same values as `nvme smart-log`. With root, a RAID Controllers block follows. It shows each MegaRAID controller with its battery, its virtual disks with their state and cache policy, and its disks. A SAS disk also shows its SMART state, temperature, power-on hours, uncorrected errors, and grown defects. A SATA disk shows its SMART state, temperature, power-on hours, endurance used, and reallocated, pending, and uncorrectable sectors.

On Linux, `-v` adds memory lines from `/proc/meminfo` and the kernel settings: anonymous and shared memory, unreclaimable slab, page tables, kernel stacks, dirty and writeback pages, committed memory against the commit limit with the overcommit mode, transparent huge pages and static huge pages, swappiness, the use of each NUMA node when there is more than one, and hardware-corrupted memory when it is not zero. The commit limit stops allocations only when the overcommit mode is `strict`.

In the process details, `-v` shows the top 10 processes by RSS, the top 5 by CPU time since start, and the top 5 by thread count. On Linux, it also counts the state of each thread, and lists threads in uninterruptible sleep (D) and zombie processes with their parent. The count uses threads, because the state of a process is the state of its main thread only. A process with one I/O thread in D does not show as D.

`Listening Ports` shows the count of TCP and UDP sockets that wait for connections. A socket on a loopback address adds to the count only. The other sockets show in a list of up to five rows with the port, the address, and the process. Sockets that differ only by address or PID show in one row, as in `edc listen`. If the addresses of a row are wider than the longest single address, the row shows the first address and the number of other addresses, for example `100.83.200.248 +1`. `-v` lists all TCP and UDP sockets. Before the list, `-v` shows summaries. On Linux, the summaries include the TCP connections by state and the listening ports with the most established connections. edc reads these from `/proc/net/tcp` and `/proc/net/tcp6`. An established connection counts for a port if its local port is a listening port. The summaries also show the processes with the most listening sockets. If a TCP listener has connections in its accept queue, the summaries show the queued count and the limit. `edc listen` shows the full table. On macOS without root, the list does not include the sockets of other accounts.

Diagnostic support tests process I/O access for the current process and PSI availability. Access to other PIDs can differ.

The Linux eBPF check reads kernel BTF and effective capabilities. It does not load or attach programs.

`prerequisites met` does not guarantee attachment. Unsupported features, absent permissions, and failed checks show their reasons.

If memory or process collection fails, the command shows the error and returns exit code `1`.

On Linux, `edc info` adds `Network Limits`: conntrack occupancy, TCP memory pages against the `tcp_mem` ceiling with the orphan socket count, the local port range and reserved ports, accept/SYN backlog limits, socket buffer ceilings, receive backlog/budgets, neighbor limits, forwarding, and `rp_filter`. Use `-v` for TCP buffer settings, sysctl names, and reasons for unavailable values. `-v` also shows the TCP socket counts and the drop and error counters that are not 0. These counters only grow after boot, so one reading cannot show when they grew. `edc check` reads them two times to see if they still grow. On Linux, `-v` adds `Kernel Limits`: the task count against `kernel.pid_max` and `kernel.threads-max`, the inotify limits per user, and `vm.max_map_count`. Each thread uses one PID, so edc compares the task count from `/proc/loadavg` with `pid_max`. Missing or inaccessible values are `unavailable`; these Linux limits are `unsupported` on macOS. Configuration alone does not establish a connection failure.

## Health check (Linux and macOS)

`edc check` looks for what is broken on a Linux or macOS host now. It reads services, processes, the load average, memory, disks, the kernel log, time, network, containers, file handles, the reboot state, and the security updates that are not installed. The built-in checks change nothing, and they send nothing over the network. The one exception is `endpoint`, which runs only when the config file lists `require_endpoints`. A [routine](#check-routines) can also run shell commands from the config file. Each finding names the edc command that shows more.

```bash
edc check
edc check --json -                  # one result for each check
edc check --group daily             # run edc check on each host of an edc remote group
```

| Check | Fail | Warn |
|---|---|---|
| `service` | a unit failed, or a unit in `require_units` is inactive or does not exist | a unit is in a state change or in `auto-restart` |
| `process` | | a defunct process, or a process that stays in D state for 1 second (edc reads its state five times, 250 ms apart) |
| `load` | the 1-minute and the 5-minute load average are both 2 times the core count or more | the same at 1 times the core count |
| `memory` | less than 5% of memory is available | less than 10% of memory is available |
| `disk` | a mount has 95% or more use, or 95% or more inode use | the same at 90%, or a mount is read-only |
| `cert` | a certificate file has expired | a certificate file expires in less than 30 days |
| `storage` | SMART reports a failing disk, the NVMe available spare is below its threshold, 100% or more of the rated write endurance is used, an md RAID array is degraded or inactive, a MegaRAID disk is failed, offline, or unconfigured bad, a MegaRAID virtual disk is not optimal, a SAS disk reports a failure prediction, or a pre-fail SMART attribute of a SATA disk is at or below its threshold. edc judges a SAS or SATA disk behind a MegaRAID controller and one attached without a RAID controller by the same rules, except for uncorrected errors in the warn column | 90% or more of the rated write endurance is used, an NVMe disk has media errors, an ATA disk has reallocated, pending, or uncorrectable sectors, an md array is in recovery, resync, or reshape, a MegaRAID disk is rebuilding or has predictive failure reports or media errors, a SAS disk reports another informational exception, has grown defects, or reached its trip temperature, a SAS disk attached without a RAID controller has uncorrected read, write, or verify errors (behind a MegaRAID controller, the media error count of the controller covers the same events), the MegaRAID battery needs a replacement, or a virtual disk fell back from write-back to write-through |
| `kernel` | an OOM kill, a disk I/O error, a read-only remount, a lockup, or an oops in the last hour | a segfault or a kernel warning in the last hour, a hung task in the last 7 days, or a hardware error in the kernel ring buffer (`/dev/kmsg`) |
| `time` | | the clock is not synchronized |
| `network` | no default route, the route interface is down or has no carrier, 90% or more use of conntrack, TCP memory, or `tcp_max_orphans` | no `/etc/resolv.conf`, no nameserver, the same use at 80%, the neighbor entry of the gateway is `FAILED` or `INCOMPLETE`, a drop counter grew in 1 second, a bond slave is down or slower than the other slaves of its bond (Linux), a physical NIC linked below its speed, dropped its link 10 or more times after boot, or had receive errors that grew in 1 second (Linux), or Tailscale needs a login, reports a health problem other than an update or `--accept-routes`, has an offline exit node, or has a node key that expires in less than 7 days |
| `endpoint` | an address in `require_endpoints` refused the TCP connection, did not answer in 5 seconds, or did not resolve | the TCP connection took more than 1 second |
| `container` | a container with a restart policy stopped with a nonzero code or for memory, or an `always` or `unless-stopped` container stopped with code 0 | a container without a restart policy stopped with an error in the last 24 hours, or a container restarts, pauses, or is unhealthy |
| `filehandles` | 90% or more of `fs.file-max` is in use | 80% or more of `fs.file-max` is in use |
| `reboot` | | a package asks for a reboot, or `/boot` has a newer kernel than the running kernel |
| `updates` | | an Ubuntu host has 1 or more security updates that are not installed |
| `bmc` | a BMC threshold sensor (temperature, fan, voltage) is at a critical (`cr`) or non-recoverable (`nr`) level | a BMC threshold sensor is at a non-critical (`nc`) level |

`load` uses the lower of the 1-minute and the 5-minute load average. Thus a short build does not warn, and the warning stops soon after the work ends. On Linux, the load average also counts tasks that wait for disk I/O. The core count on Linux is all online cores of the host, also when `taskset` or `CPUAffinity` limits edc to some of them. `next` is `edc top`, which shows the processes.

A `fail` makes the exit code 1. Some counters, such as NIC drops, only grow after boot. One reading cannot show when they changed. Thus on Linux, `network` reads the drop counters two times, 1 second apart. If a counter grew, the check warns. The counters are listen overflows and drops, softnet drops, NIC missed and FIFO errors, conntrack drops and insert failures, UDP receive buffer errors, and TCP memory pressure and aborts. If `--timeout` ends before the second reading, edc does not judge the counters, and the summary tells you. A virtual interface, such as tun, WireGuard, or Tailscale, reports the link state `unknown`. edc does not judge that state. For the gateway, edc reads only the neighbor table and sends no packets. If the table has no entry for the gateway, the host did not send to it yet, and edc does not warn. On Linux, edc reads the `mii_status` and the speed of each bond slave, including backup slaves. In active-backup mode, the bond shows only the speed of the active slave. If it fails over to a slower slave, the bond becomes slower. In 802.3ad mode, the kernel does not aggregate ports of different speeds. If edc cannot read `mii_status`, it does not judge that slave. The link failure count of a bond slave is not judged, because it only grows after boot. On Linux, edc also reads each physical NIC with its link up. A port that is down because nobody uses it is not judged. edc reads the advertised link modes of the NIC and of its link partner with the `ETHTOOL_GSET` ioctl, which does not need root. If the NIC linked below the fastest speed that both ends advertise, a bad cable made it slow down. If a NIC that supports 1 Gb/s or more linked at 100 Mb/s or less, the warning names the fastest speed that the partner advertises. Some drivers do not report the partner. Then edc does not judge a 10 Gb/s NIC at 1 Gb/s, because that port can be intended. The kernel counts each link change in `carrier_changes`, up and down, from boot. If the link dropped 10 or more times, the check warns and shows the uptime, because the count means nothing without the period. edc warns about CRC and frame errors only if they grew in 1 second. The total since boot shows only next to another warning for the same NIC. A bond slave that a NIC warning already names is not repeated in the bond warning. If `tailscaled` runs, edc asks its local socket for the status. It sends no packets to the tailnet. `Stopped` is not judged, because `tailscale down` can be intended. If the socket does not answer in 1 second, the summary tells you and edc does not judge it. edc does not read the Mac App Store app of Tailscale.

On Linux, `kernel` reads `/dev/kmsg` a second time for hung tasks and hardware errors. The ring buffer keeps the lines of the current boot. When the buffer is full, the kernel drops the oldest lines, and the summary gives the date of the oldest line that remains. A hardware error line stays until a reboot, also after a repair. Thus a hardware error warns and does not fail. If edc cannot read `/dev/kmsg`, `kernel` checks these signals only for the last hour and shows a warning. The kernel stamps `/dev/kmsg` lines with the time since boot, and that clock can drift from the wall clock on a host that runs for a long time. On a host up for 513 days, the lines were about one day earlier than in the journal. Thus on such a host, the 7-day limit and the dates in the evidence are approximate.

On macOS, the checks read other sources:

| Check | macOS source | Difference from Linux |
|---|---|---|
| `service` | `launchctl list` | A job that is not running and ended with a positive exit code is failed. A job that ended by a signal, such as `-9` for an idle agent, is not. As a user, edc sees the agents of your session. With `sudo`, it sees the system daemons. `next` is `launchctl list <label>`. |
| `process` | `ps` | Only defunct processes count. macOS has no D state with the Linux meaning. |
| `memory` | `kern.memorystatus_vm_pressure_level` | The pressure level decides: `warn` warns and `critical` fails. Free memory is low on macOS by design. |
| `disk` | `df` and `statfs` | Read-only mounts are not judged. They are the sealed system volume or a disk image, such as a mounted installer, that is full by design. |
| `storage` | `diskutil list physical`, `diskutil info` | edc reads the SMART status and the NVMe values of each physical disk. It does not need root or `smartctl`. macOS has no md RAID. |
| `network` | `route -n get default`, `ifconfig <interface>`, the neighbor table, `/etc/resolv.conf`, the Tailscale socket or the `/Library/Tailscale` port file | conntrack, TCP memory, orphan sockets, and drop counters are not checked. An interface without a `status` line, such as `utun`, has the link state `unknown`. |
| `kernel` | `/Library/Logs/DiagnosticReports`, `~/Library/Logs/DiagnosticReports` | A report written in the last hour counts. A kernel panic and a `JetsamEvent`, which means that the kernel ended processes for memory, fail. An app crash report or a hang report warns. CPU and wakeup reports do not count. |
| `load` | `vm.loadavg` | The same limits. |
| `container`, `filehandles` | Docker socket, `kern.num_files` and `kern.maxfiles` | Same as Linux. |
| `thermal` | `notifyutil -g com.apple.system.thermalpressurelevel` | macOS only. `heavy` warns, and `trapping` or `sleeping` fails. `moderate` is common under load and does not warn. |
| `backup` | `tmutil destinationinfo`, `tmutil latestbackup` | macOS only. A latest Time Machine backup older than seven days warns. Without a destination, it shows `skip`. |

On Linux, `storage` reads `/proc/mdstat`, the NVMe SMART/Health log, and `smartctl --json`. edc reads the NVMe log itself with the NVMe admin ioctl, so an NVMe disk does not need `smartctl`. edc also reads a SATA or SAS disk that is attached without a RAID controller. edc uses `smartctl` only for the other disks. If `smartctl` is not installed and edc cannot read any disk itself, the SMART part shows `skip`. If the host also has other disks, edc judges the disks that it reads and adds a warning line for the other disks. Install `smartmontools` to check them. The NVMe ioctl, `SG_IO`, and `smartctl` need root. Without root, edc judges only the md arrays and adds a warning line. A disk behind a MegaRAID controller shows its `-d` type, for example `/dev/bus/0 [megaraid,1]`.

edc also reads MegaRAID controllers, such as Dell PERC, without `smartctl`. It sends five read-only commands to the `megaraid_sas` management device: the disk list, the disk information, the virtual disk list, the virtual disk properties, and the battery status. The kernel does not create a device file for this device. Thus edc makes the device file in a temporary directory under `/dev`, opens it, and removes it at once. This needs root. The battery check follows the OpenBSD `mfi` driver. For a BBU, a battery that is missing, needs a replacement, or has low capacity warns. For an iBBU, low voltage, discharging, and a requested or active learn cycle also warn. Thus a routine learn cycle on an iBBU warns while it runs. A virtual disk whose default cache policy is write-back but that now uses write-through also warns. The controller does this when it cannot trust the battery. If edc reads a controller, `smartctl` is not necessary for the virtual disks of that controller.

For each SAS disk behind the controller, edc also sends SCSI commands through the controller, as `smartctl -d megaraid,N` does. It sends only LOG SENSE and READ DEFECT DATA. These commands read the disk state and do not change it. edc first asks the disk for its list of log pages. Then it asks only for the pages in that list. edc does not send these commands to a SATA disk, or to a failed, offline, or unconfigured bad disk. A failure prediction (ASC 0x5D) in the informational exceptions page fails. Another code in that page warns. Grown defects warn, the same as reallocated sectors on an ATA disk. A temperature at or above the trip temperature of the disk warns. The uncorrected errors in the log pages are the same events as the media errors of the controller. Thus they do not make a new warning. The media error line shows the grown defects and the power-on time instead. If `smartctl` also reads a disk and reports that its SMART state failed, edc does not report the code of that disk again.

For each SATA disk behind the controller, edc sends ATA SMART commands in an ATA PASS-THROUGH(16) command, as `smartctl -d megaraid,N` does for a SATA disk. It sends only SMART READ DATA, SMART READ THRESHOLDS, and SMART READ LOG for the log directory and the Device Statistics log. ATA PASS-THROUGH can carry any ATA command, so edc builds the command from these three only. A pre-fail attribute at or below its threshold fails. ATA defines this as a sign of an imminent failure. An old-age attribute below its threshold does not fail. Reallocated, pending, and uncorrectable sectors (attributes 5, 197, and 198) warn. The endurance used comes from the Device Statistics log, because the wear attribute has a different number on each vendor. It uses the same limits as the NVMe endurance. edc does not read the SMART health status of a SATA disk, because the disk returns it in registers that the controller does not pass back. If `smartctl` also reads a disk and reports a failed SMART state or bad sectors, edc does not report them again. edc still judges the endurance, because `smartctl` does not read it for an ATA disk.

edc also reads the SMART data of a SATA or SAS disk that is attached without a RAID controller. It sends the same read-only commands as for a disk behind a MegaRAID controller, with the `SG_IO` ioctl on the block device. edc selects a disk only if all of these conditions are true. The SCSI device type is 0. The disk is not removable. The disk is not on USB, and it is not behind a MegaRAID controller. A disk with the vendor `ATA` is a SATA disk. A disk on a SAS end device is a SAS disk. edc sends no command to other devices, for example the virtual disk of another RAID controller. Some virtual machines show a virtual disk with the vendor `ATA`, for example `QEMU HARDDISK`. edc does not read these disks, because QEMU returns SMART values that it makes up. The verdicts are the same as for a disk behind a MegaRAID controller. A SAS disk has no media error count from a controller, so uncorrected errors in its log pages warn. If `smartctl` also reads the same disk, edc keeps the verdict of `smartctl` and counts the disk once. edc adds only the endurance of a SATA disk, because `smartctl` does not read it. A SMART command can wake a disk in standby, the same as `smartctl` without `-n standby`.

`time`, `reboot`, and `updates` show `skip` on macOS. Linux results do not include `thermal` and `backup`. `bmc` runs `ipmitool sdr list full` once and needs root. It appears only on a Linux host with an IPMI device (`/dev/ipmi0`, `/dev/ipmi/0`, or `/dev/ipmidev/0`). The check reads only the state of threshold sensors. A discrete sensor, such as a battery or a power supply, has only `ok` or `ns`, and `ns` also means an empty slot. Thus the check does not judge discrete sensors.

`reboot` reads `/var/run/reboot-required`, `/var/run/reboot-required.pkgs`, and the kernels in `/boot`. The summary names the reason. A newer kernel in `/boot` means that the update takes effect only after a reboot. A package other than the kernel can also ask for the reboot, and its update can need the reboot too. The evidence shows the time of the request with the number of days, the installed kernels with the running kernel and its boot time, and the packages of the request. Without `-v`, each part of the evidence shows its first 5 lines and the number of the other lines. `-v` and `--json` show all lines.

`updates` runs `/usr/lib/update-notifier/apt-check` with `LC_ALL=C` and reads the counts from its standard error. The counts come from the local apt cache of the last `apt update`. edc does not connect to a server, and it does not compare the packages with CVE lists. The summary shows the number of security updates and the number of all updates. The evidence shows the time of the last successful `apt update` with the number of days. That time is the modification time of `/var/lib/apt/periodic/update-success-stamp`. If the file does not exist, the evidence is empty. `apt-check` takes about 1 second, so `edc check` can take about 1 second more. A Linux host without `apt-check` shows `skip`. If `apt-check` fails, does not finish in 10 seconds, or gives an unknown output, the check shows `skip` with the reason.

If `service` finds failed units, the summary names first the units that must keep running. A unit that `systemd-run` made without `--unit`, such as `run-r…` or `run-p…-i….service`, comes after them, and `next` opens the first unit of the list.

`--group` uses the inventory and the OpenSSH setup of `edc remote`. Each host must have an edc with `check`. The table shows one row for each host. If a host gives no result, the row shows the reason, for example an SSH failure or an edc without `check`.

To accept a known finding, add a `[check]` table to `config.toml`:

```toml
[check]
accept = ["reboot"]
accept_units = ["systemd-networkd-wait-online.service"]
accept_containers = ["job-*"]
accept_mounts = ["/media/*"]
require_units = ["nginx.service"]
cert_paths = ["/etc/myapp/tls/*.crt"]

[check.limits]
disk = [90, 95]
memory_available = [10, 5]
usage = [80, 90]
```

`endpoint` is the only check that sends packets. It appears only when `require_endpoints` holds at least one `host:port`, in `[check]` or in a routine. edc opens one TCP connection to each address at the same time, waits up to 5 seconds for each, and closes the connection. It sends no data. The fail line names the address and the cause, and `next` gives the `edc tcp check` command for the first failed address.

`accept` holds check names from the table above. An accepted check shows as `skip`, and its summary starts with `accepted (warn)` or `accepted (fail)`. In JSON, `metrics.accepted_status` holds the original status.

`accept_units`, `accept_containers`, and `accept_mounts` hold glob patterns. The check does not judge a name that matches a pattern. The summary ends with the number of accepted names, and `metrics.accepted` holds the names.

`cert` reads the first certificate of each file. It looks in these places: `/etc/letsencrypt/live/*/cert.pem`, the Kubernetes and etcd files in `/etc/kubernetes/pki`, the kubelet files in `/var/lib/kubelet/pki`, and the absolute paths of `ssl_certificate` and `SSLCertificateFile` in the nginx and Apache configs. `cert_paths` adds absolute glob patterns. A file without a certificate, for example a key file, is skipped. The CA bundle in `/etc/ssl/certs` is not read, because it always holds some expired roots. Without root, the files that need root are listed in a warning line. If no file can be read, the check shows `skip`.

Each value in `[check.limits]` is `[warn, fail]` in percent. `usage` applies to conntrack, TCP memory, and file handles. `memory_available` is the share that is left, so its warn value must be at least its fail value.

With `--group`, each host reads its own config file. Put the `[check]` table on the host that the finding comes from.

### Check routines

A routine is a named set of rules in `config.toml`. Run it with `edc check <routine>`, or with `edc check --group <name> --routine <routine>` on each host of a group.

```toml
[check.routines.web]
checks = ["service", "disk", "kernel", "network", "endpoint"]
require_units = ["nginx.service", "app-api.service"]
require_endpoints = ["db.internal:5432", "cache.internal:6379"]

[[check.routines.web.commands]]
name = "app-health"
run = "curl -fsS http://localhost:8080/health"
timeout = "5s"
level = "fail"
```

`checks` selects the checks to show. If `checks` is empty, the routine shows all checks. The accept lists, `require_units`, `require_endpoints`, and `cert_paths` add to the values in `[check]`. If `checks` is not empty and does not hold `endpoint`, the routine does not connect to the endpoints. A value in the `limits` table of the routine replaces the same value in `[check.limits]`.

Each command runs with `sh -c`, and its result is `check.cmd.<name>`. Exit code 0 is `pass`. Another exit code is `fail`, or `warn` if `level = "warn"`. A command that does not end in `timeout` (default 10s) is `fail`, and edc stops the command and its child processes. The result keeps the last ten lines of output, up to 4 KiB. Add `cmd.<name>` to `accept` to accept the result of a command.

edc runs the commands only if other users cannot change the config file. edc checks the file that it read and each parent directory. If the group or others can write one of them, or another user owns one of them, each command shows `skip`. A directory with the sticky bit, such as `/tmp`, can be writable by others. `sudo edc check` reads the config file of root, so this rule stops other users from running commands as root.

Routine and command names use only `a-z`, `0-9`, `_`, and `-`.

### Webhook notifications

`edc check --notify` and `edc jobs --notify` send the result to the webhooks in `config.toml`. Run them from cron or a systemd timer to get a message when a host breaks.

```toml
[[notify.webhooks]]
name = "ops"
url = "https://hooks.slack.com/services/T000/B000/XXXX"
format = "slack"   # json (default), slack, or discord
on = "warn"        # fail (default), warn, or always
```

```bash
edc check --notify
edc jobs --notify
```

`format = "slack"` sends `{"text": ...}`, which Slack, Mattermost, and Rocket.Chat accept. `format = "discord"` sends `{"content": ...}`. `format = "json"` sends the host, the command, the summary, and the results that are not `pass`. The message starts with the host, the command, and the counts, and lists up to 10 `fail` and `warn` results with their `next` command. A webhook sends only when the result reaches its `on` level.

If a webhook does not answer with a 2xx status, edc writes the reason to stderr and the exit code is 1, also when the check passed. The error shows only the scheme and the host of the URL, because the path of a Slack or Discord URL is a secret. edc does not send when `config.toml` or a directory above it can be changed by another user. It uses the same rule as the routine commands. `--notify` does not work with `--group`. edc sends a message on every run. It does not remember the last result.

<a id="host-audit-linux"></a>

## Host audit (Linux and macOS)

`edc audit` reads the exposure and the settings of a Linux or macOS host. On Linux, it reads files, sysctl values, the listening sockets, the login records, `/proc`, the docker socket, and the containerd task directories. The macOS sources are in the macOS paragraph below. It changes nothing, and it sends nothing over the network. If the page cache holds these files, it ends in less than one second. The first run on a host with a large journal can take several seconds.

```bash
sudo edc audit
sudo edc audit -v               # add the evidence of each pass result
sudo edc audit --json -         # one result for each check
```

A `warn` or `fail` result shows its evidence below the summary, for example the logins, the processes, or the files that the check found. `-v` also shows the evidence of a `pass` result. In the evidence, a line without indent is a finding, an indented line is a value that edc read for the finding, and a line that starts with `→` is the explanation of edc. With color, findings are bold and explanations are gray.

| Check | Fail | Warn |
|---|---|---|
| `net.exposed` | a database or control port listens beyond loopback, and the host firewall accepts inbound traffic | the same port, but the firewall drops by default or edc cannot read it |
| `net.firewall` | | the input chains have no rule |
| `net.ipv6_open` | | the host has a public IPv6 address, the IPv6 input accepts by default, and a socket listens on IPv6 |
| `net.ip_forward` | | forwarding is on, and edc finds no container runtime |
| `net.reverse_tunnel` | | an sshd connection process listens on a port (`ssh -R`), or an ssh client on this host opens a tunnel with `-R`, `-w`, `RemoteForward`, or `Tunnel` |
| `ssh.root_login` | | `PermitRootLogin yes` |
| `ssh.password_auth` | `PermitEmptyPasswords yes` with password login | password login is on |
| `ssh.forwarding` | | `GatewayPorts yes` or `clientspecified`, or `PermitTunnel` is on |
| `ssh.key_files` | another user can write `~/.ssh` or a file of `AuthorizedKeysFile` | |
| `ssh.key_changed` | | the mtime or the ctime of a file of `AuthorizedKeysFile` is in the last 7 days |
| `ssh.extra_sshd` | | an sshd listener runs outside `ssh.service` or `sshd.service`, or two or more sshd listeners run on a host without systemd |
| `user.uid0` | an account other than root has UID 0 | |
| `user.empty_pass` | an account has an empty password | |
| `user.sudo_nopass` | | a sudo rule runs every command without a password |
| `user.sudo_escape` | | a `NOPASSWD` sudo rule allows a command that can start a shell, such as `vim` or `find` |
| `user.root_groups` | | the `docker` or `lxd` group has members |
| `login.mismatch` | `lastlog` records a login that `wtmp` does not record, or `wtmp` and the sshd journal record a later login than `lastlog` | a remote terminal login in `wtmp` has no sshd `Accepted` entry in the journal, `wtmp` has records filled with zeros, or `wtmp` is empty and `lastlog` has logins |
| `login.local_source` | | the sshd journal has an `Accepted` login from a loopback address or from an address of this host |
| `history.tampered` | a bash or zsh history file links to `/dev/null` or is a character device, or it is empty or missing after a session of more than one minute | the history file did not change during the last session of more than one minute |
| `history.disabled` | | a start file turns off the history: `unset HISTFILE`, `HISTFILE=/dev/null`, `HISTSIZE=0`, `HISTFILESIZE=0`, `SAVEHIST=0`, or `set +o history` |
| `proc.unusual_exe` | | a process runs from `/tmp`, `/var/tmp`, or `/dev/shm`, from memory (`memfd`), or from a file or a shared library that was deleted outside the package directories |
| `proc.preload` | | `/etc/ld.so.preload` has an entry, or a process runs with `LD_PRELOAD` |
| `proc.socket_shell` | | the standard input or output of a process is a TCP connection (reverse shell) |
| `proc.raw_socket` | | a process holds a packet or raw socket, and its executable is in a temporary directory, deleted, in memory, or in no dpkg package |
| `proc.remote_share` | | a tool that shares a terminal through an outside relay runs (`tmate`, `sshx`, `upterm`, `tty-share`), or a tunnel tool runs outside a systemd system service (`ngrok`, `cloudflared`, `frpc`, `chisel`, `bore`) |
| `persist.changed` | | a cron, systemd, launchd, startup, `sudoers.d`, `pam.d`, `ld.so.conf.d`, udev, or motd file, or a shell start file or `~/.ssh/rc` of an account, changed in the last 7 days |
| `file.sensitive` | other users can read `/etc/shadow`, or write `/etc/passwd`, `/etc/sudoers`, or `docker.sock` | |
| `file.path_writable` | other users can write a directory in the root `PATH`, or `PATH` has a relative entry | |
| `file.root_exec` | a user other than root owns or can write a file that a root cron job or service runs, or a directory on the path to it | a group can write that file or a directory on the path to it |
| `file.pkg_modified` | the MD5 of a binary or a PAM module differs from the dpkg checksum of its package | a binary or a PAM module of those packages is missing |
| `file.suid` | | a setuid, setgid, or file-capability file in a PATH directory belongs to no dpkg or rpm package |
| `kernel.sysctl` | | a hardening value differs from the recommended value |
| `kernel.taint` | | `/proc/sys/kernel/tainted` shows a forced (F), out-of-tree (O), or unsigned (E) module |
| `kernel.lsm` | | neither AppArmor nor SELinux enforces: the module is not in the LSM list, is disabled, has no AppArmor profile in enforce mode, is permissive, or its state cannot be read |
| `docker.escape` | | a running docker container is privileged, uses the host PID namespace, adds a capability such as `SYS_ADMIN`, mounts `docker.sock` or `containerd.sock`, or mounts the host `/` with write access |
| `containerd.escape` | | a running container of containerd or Kubernetes has a setting that `docker.escape` looks for |
| `ctr.privileged` | edc holds every capability, so the container is privileged | |
| `ctr.docker_sock` | `/var/run/docker.sock` or `/run/docker.sock` is a socket in the container | |
| `ctr.root_user` | | edc runs as UID 0 in the container |
| `ctr.host_ns` | the container uses the PID namespace of the host | |
| `mac.sip` | | `csrutil` reports that System Integrity Protection is disabled or uses a custom configuration |
| `mac.gatekeeper` | | `spctl` reports that Gatekeeper assessments are disabled |

The database, file sharing, remote desktop, and control ports are 111, 139, 445, 2049, 2181, 2375, 2376, 2379, 3306, 3389, 4369, 5432, 5672, 5900, 5984, 6379, 8086, 8500, 9042, 9092, 9200, 10250, 11211, 15672, and 27017. If the host firewall drops inbound traffic, `net.exposed` also gives a warning for the other ports that docker publishes on all addresses. Those ports pass the FORWARD chain, so the INPUT drop does not apply to them. edc reads these ports from `docker-proxy` and from the docker socket, so it also finds them when the docker daemon runs with `userland-proxy=false`.

The `ctr.*` checks run only inside a container. edc finds the container with the same markers as `edc info`: `KUBERNETES_SERVICE_HOST`, `/.dockerenv`, or `/run/.containerenv`. On a host, the report does not show these checks. If the container uses the PID namespace of the host, `ctr.host_ns` also compares the network namespace with the namespace of PID 1.

The `mac.*` checks run only on macOS. On Linux, the report does not show these checks.

`kernel.sysctl` compares each value with a recommended value. The kernel values are `kernel.randomize_va_space` (2), `kernel.kptr_restrict` (1 or more), and `kernel.dmesg_restrict` (1). The other kernel values are `kernel.yama.ptrace_scope` (1 or more), `kernel.unprivileged_bpf_disabled` (1 or more), and `kernel.perf_event_paranoid` (2 or more). The file system values are `fs.suid_dumpable` (0 or 2), `fs.protected_symlinks` (1), and `fs.protected_hardlinks` (1). The check also reads `fs.protected_fifos` (1 or more) and `fs.protected_regular` (1 or more). The network values are `net.ipv4.conf.all.accept_redirects` (0), `net.ipv4.conf.all.accept_source_route` (0), and `net.ipv4.tcp_syncookies` (1 or more). If a value is not in `/proc/sys`, the result does not show it. The check does not read `kernel.kexec_load_disabled`, `kernel.unprivileged_userns_clone`, `net.ipv4.conf.all.rp_filter`, or `kernel.sysrq`. Distribution defaults of these values differ from the recommended value. A rule for them will warn on a default host, so the check has no such rule.

The login and history checks compare records that an intruder can change. A `fail` tells you that two records disagree. It is not proof of an intrusion. Each result names the start of `wtmp`, because edc cannot compare a login before that time.

`login.mismatch` reads `/var/log/wtmp`, the uncompressed `/var/log/wtmp.1`, and `/var/log/lastlog`. It compares the last login of each account in `lastlog` with the `wtmp` logins. The user, the terminal, and the time must agree within one second. edc reads only the last 64 MiB of each `wtmp` file. It does not read the SQLite records of `wtmpdb` or `lastlog2`. If only those records exist, `login.mismatch` shows `skip`.

As root, edc also reads the `systemd-logind`, `sshd`, and `sshd-session` journal entries of the last 7 days. The PID of the sshd process joins the three sources. sshd writes only sessions with a terminal to `wtmp`, so `scp`, `sftp`, and `ssh host command` show only in the journal. With `-v`, `login.mismatch` lists these logins by user, host, and method. They do not change the result.

The journal also checks `wtmp` and `lastlog` in the other direction. sshd writes `lastlog` at each terminal login, so a later login in `wtmp` and in the journal means that `lastlog` went back. A remote terminal login in `wtmp` without an `Accepted` entry gives a warning. journald can drop entries under its rate limit, so this is not a `fail`. OpenSSH 9.8 and later write the same PID to `wtmp`, to the `Accepted` entry, and to logind. One connection can open several terminals, for example with `ControlMaster`. Thus edc joins a `wtmp` login with the `Accepted` entry of the same PID, user, and address if the login starts before the connection ends. If `wtmp` holds a host name instead of an address (`UseDNS yes`), edc does not compare the address. The connection ends at the `session closed` entry of that PID, or at the next `Accepted` entry of that PID. A later login has a reused PID, and edc does not join it. If a connection started before the 7 days, edc uses the other journal entries of its PID and the user in its `session closed` entry. Before 9.8, `wtmp` holds the PID of the shell. If the PID of a login does not match, edc joins the login with an `Accepted` entry of the same user and host within 2 seconds, and a warning tells you the number of these logins. If two entries match, edc does not take a session end from the journal. If no login matches, edc does not join the two sources. Before 9.8, a second terminal on one connection (`ControlMaster`) has no new `Accepted` entry. If such a login is still open, edc follows the parents of its shell to the sshd process of the connection and joins the login with that `Accepted` entry. A closed login of this kind can have a reused shell PID, so edc does not follow its parents. If no login joins by PID, edc joins it with a connection of the same user and host that was open when the login started. A warning tells you the number of these logins. If the journal has no `Accepted` entry, edc compares the logins after the first journal entry.

`login.local_source` reads the `Accepted` entries of `sshd` and `sshd-session` in the same journal range as `login.mismatch`. It needs root, but it does not need `wtmp`. If edc cannot read the journal, the check shows `skip`, not `pass`.

A login is local if its source is a loopback address or an address of an interface of this host. A tunnel, a relay tool, and a local `ssh` command all give such a login. sshd sees a process on this host as the client. The check gives a warning if the range has one such login.

The evidence shows an open connection first. The peer is the process that holds the other end of the connection. The line shows the PID, the name, the executable, and the arguments of the peer, up to 3 peers. edc masks secret values in the arguments. If edc finds no peer, the line says so. With `ssh -L`, `-D`, or `-J`, the peer is an `sshd-session` process that carries the tunnel. Then the line also names the ssh login that opened the tunnel: the user, the source address and port, the method, and the time. If that login is older than the journal range, the line shows the source address and port only. A connection is open only if the sshd process of the `Accepted` entry still holds the server socket. All other logins are closed. The evidence groups them by user, source, and method, with the count and the last time. It shows up to 10 lines. To accept a known tunnel, add `login.local_source` to `accept`.

The check has these limits. The address list is the list at the time of the run. If the address of the host changed in the last 7 days, edc can miss a login from the old address. If a relay ends on another host, sshd sees the address of that host. An address inside a container is not an address of this host. A login that does not pass through sshd is not in the journal, and a deleted journal hides logins. If the source is a name, not an address, edc does not judge the entry, and a warning tells you the number. If edc cannot read the interface addresses, it compares loopback sources only. If edc cannot read the TCP table, it does not look for peers. A warning tells you in both cases. The peer lookup relies on the behavior of OpenSSH 10.0. On another version, an open connection can show as a closed login.

`history.tampered` checks the accounts with UID 0 or UID 1000 and above that use bash or zsh. It compares the history file with the `pts/*` sessions in `wtmp`. A shell writes the history when it exits, so the file must change after the session starts. Some systems do not write a logout record to `wtmp`. On these systems, edc takes the session end from the `systemd-logind` journal. If neither source has the end, edc checks only the link to `/dev/null`, and a warning tells you the number of accounts that it did not compare. edc does not check an account if a start file sets `HISTFILE` to another path, or if zsh has no `HISTFILE`. edc also does not check an account if its start files set `HISTSIZE=0`, `HISTFILESIZE=0`, `SAVEHIST=0`, or `set +o history`, because then an empty history is normal. A symlink to a missing file and a directory count as a missing history file. A warning names each of these accounts. The check reads the history settings in the start files, but it does not run the shell. If a later start file changes a setting again, edc uses the later value. The evidence of `history.disabled` shows the file, the line, and the setting, but not the full line.

The SSH key checks read the files of `AuthorizedKeysFile`. The default is `.ssh/authorized_keys .ssh/authorized_keys2`. A warning tells you if `AuthorizedKeysCommand` supplies keys, because edc cannot check them. `ssh.key_changed` uses the later of the mtime and the ctime of each file. `touch` can set the mtime back, but not the ctime. Administrators add keys after a login too, so the check gives a warning only. The evidence shows the last `wtmp` login before the change.

The backdoor checks read `/proc` once. `net.reverse_tunnel` looks for an sshd connection process that listens on a port. An `ssh -R` client opens such a port, and a connection to it goes through the ssh connection. The check ignores loopback ports 6010 to 6099, because `ssh -X` uses them for X11. It also reads the arguments of each `ssh` client on this host. A `-R`, `-w`, `RemoteForward`, or `Tunnel` option opens a way from the remote host into this host. A `-L` or `-D` client is common, so the check ignores it. `RemoteForward` in `~/.ssh/config` is not in the arguments, so the check does not see it.

`ssh.extra_sshd` reads the cgroup of each sshd listener. An sshd outside the ssh service can use its own config and log file, so its logins can miss the journal. An sshd in a container is not judged. `proc.socket_shell` gives a warning if the standard input or output of a process is a TCP connection. `bash -i >& /dev/tcp/<host>/<port>` makes this shape. A daemon that writes only its standard error to a socket is not judged. `proc.raw_socket` reads `/proc/net/packet`, `/proc/net/raw`, and `/proc/net/raw6`. A passive backdoor waits for a special packet on such a socket and has no listening port. A holder from a dpkg package, such as `systemd-networkd`, is not judged. `proc.remote_share` finds these tools by the executable name. It does not use the connection state, because a tool without a connection can connect again. The evidence shows the login session from `/run/systemd/sessions`, and tells you if that session ended. `audit.accept` works on the full check, so a tunnel tool in a systemd system service is not judged.

`kernel.taint` reads `/proc/sys/kernel/tainted` and `/sys/module/*/taint`. The evidence names each tainted module and its file under `/lib/modules`. A module that has no file there was loaded from another path. A DKMS module, such as a GPU driver, also sets the taint, so the check gives a warning only. The proprietary (P) and livepatch (K) flags are not judged. The kernel keeps the taint until a reboot. `kernel.lsm` reads `/sys/kernel/security/lsm`, `/sys/module/apparmor/parameters/enabled`, and `/sys/fs/selinux/enforce`. If edc cannot read the LSM list, the check shows `skip`. The evidence also shows `/sys/kernel/security/lockdown`, but the lockdown mode does not change the result. The check shows `pass` if AppArmor or SELinux enforces. If edc cannot read the state of a listed module, edc does not count that module as enforcing. For AppArmor, edc also counts the profiles in enforce mode in `/sys/kernel/security/apparmor/profiles`. If no profile is in enforce mode, AppArmor does not enforce. Only root can read this list. If edc cannot read it, edc cannot tell if AppArmor enforces. Then the check shows `skip`, not `pass`, unless SELinux enforces. Default Ubuntu reports `[none]`, so a judgment on it will warn on a default host. `file.pkg_modified` compares the MD5 of the binaries and the PAM modules of 18 packages, such as `openssh-server`, `sudo`, `procps`, `coreutils`, and `libpam-modules`, with `/var/lib/dpkg/info/*.md5sums`. It skips a path that `dpkg-divert` moved. A host without dpkg shows `skip`. `file.suid` reads the entries directly inside the root PATH directories, `/usr/local/bin`, and `/usr/local/sbin`. It does not read subdirectories or other paths, such as `/opt` or home directories. If two PATH entries resolve to the same directory, edc reads it once. If an entry is a symlink to a file, edc examines the target file, also when the target is outside these directories. The setuid bit and the capabilities of the target apply when a user runs the symlink. A regular file with the setuid or setgid bit or a `security.capability` xattr is a candidate. edc does not judge a candidate that a dpkg package owns. On a host without dpkg records, edc asks `rpm -qf` for the owner of each file if rpm records are there. If the host has neither, or rpm cannot answer, the check shows `skip`. edc reads at most 20000 entries in one directory, and a warning names a directory with more. If edc cannot read the capability of any file, the check shows `warn` or `skip`, never `pass`.

`file.root_exec` reads `/etc/crontab`, `/etc/cron.d/*`, and the root crontab in `/var/spool/cron/crontabs/root` or `/var/spool/cron/root`. It also reads the `*.service` files directly in `/etc/systemd/system` and the scripts directly in `/etc/cron.hourly`, `/etc/cron.daily`, `/etc/cron.weekly`, and `/etc/cron.monthly`. In the cron directories, edc examines only the files that `run-parts` runs. A file must have an execute permission. On a Debian-based host, its name must hold only letters, digits, `_`, and `-`. On other distributions, edc omits a file with a suffix such as `~`, `.rpmsave`, or `.rpmnew`. It checks only root jobs: cron lines with the user `root`, the root crontab, and units with no `User=` or with `User=root`. From a unit, it reads `ExecStart`, `ExecStartPre`, `ExecStartPost`, `ExecStop`, `ExecStopPost`, and `ExecReload`. The target is the first word of the command, after edc removes the systemd prefixes `-`, `@`, `+`, `!`, and `:`. For a job such as `/usr/bin/python3 /opt/job.py`, edc also examines the script that the shell or interpreter runs, if the job gives it as an absolute path. edc does not examine the value after `-c`, `-e`, or `-m`, or a script with a relative path. edc does not read the value of an option such as `python3 -W ignore` or `perl -I /opt/lib` as the script. For `bash -i` with `--rcfile` or `--init-file`, edc also examines the init file, because `bash -i` runs it before the script. Without `-i`, bash does not read the file, so edc does not examine it. edc resolves symlinks and checks the real file. edc also checks each directory on the path from `/` to the real file, and each directory that holds a symlink on that path. A user who can write one of them can replace the file that root runs. If other users can write one of them, or a user other than root owns one of them, the check fails. edc does not judge a command without an absolute path, such as `sh -c` or `cd /srv && ./run`. It does not read the command inside a shell wrapper. It also does not judge a path with a variable (`$` or `%`) or a missing file. A warning tells you the number of these commands. edc reads the drop-in files (`*.service.d/*.conf`) in `/etc/systemd/system` after the unit file, in name order, and uses the `User=` and the commands that they set. If `/etc` has only drop-in files for a unit, edc reads the unit file in `/usr/lib/systemd/system`. In a unit with a `User=` other than root, edc examines only the commands with the prefix `+` or `!`, because systemd runs them as root. edc does not read a unit in `/usr/lib/systemd/system` that has no drop-in file, a drop-in file in `/run`, or a user crontab. A systemd timer starts a unit, and edc reads that unit only if the unit file is directly in `/etc/systemd/system`. edc does not read the group of a file. Thus a file that a group can write gives a warning, even if the group is root. If edc cannot read a job file or a target, a warning names it.

`persist.changed` reads the files that run commands at login, at boot, or on a schedule. It uses the later of the mtime and the ctime of each file. A symlink that `systemctl enable` makes counts as a file. If dpkg rewrote the list of the owning package within one hour of the change, the change came from a package upgrade, and the check does not judge the file. A warning tells you the number. The evidence shows the last `wtmp` login before each change. `docker.escape` reads the running containers through the docker socket. edc chooses the socket in the same order as `edc ctr`, so `DOCKER_HOST` and a docker context, such as rootless Docker, apply. If edc cannot choose a socket, `docker.escape` shows `skip` with the reason. A read-only mount of the host `/` and the host network are not judged, because monitoring containers use them often. `containerd.escape` reads the containers that containerd or Kubernetes runs without docker.

`containerd.escape` reads `<namespace>/<id>/config.json` under `/run/containerd/io.containerd.runtime.v2.task` and `/run/k3s/containerd/io.containerd.runtime.v2.task`. It skips the `moby` namespace, because docker makes those containers and `docker.escape` reads them. A container uses the host PID namespace if its config has no PID namespace, or if the namespace path points to the host PID namespace. edc compares the link target of the path with the number of the host PID namespace. Thus edc also finds a path to a host process other than PID 1. If edc cannot read the link, only `/proc/1/ns/pid` counts as the host. A pod container that shares the PID namespace of its pause container does not use the host PID namespace. A container is privileged if it holds `SYS_ADMIN`, `SYS_MODULE`, `SYS_PTRACE`, `SYS_RAWIO`, and `DAC_READ_SEARCH` together. edc does not judge the pause containers of Kubernetes pods. On a Kubernetes node, system DaemonSets such as the CNI (for example `calico-node`) and `kube-proxy` run privileged. Thus the check warns on a default node. If the evidence names only those containers, `accept` can accept the check. As with `docker.escape`, edc does not judge a read-only mount of the host `/` or the host network. If no task directory exists, the check shows `pass`. If edc cannot list a task directory, for example without root, the check shows `skip`. A config that is not JSON or is larger than 16 MiB adds to a warning. If edc can read no config, the check shows `skip`. edc does not read CRI-O or podman containers.

`proc.unusual_exe` reads `/proc/<pid>/exe`. It ignores a deleted binary under `/usr`, `/bin`, `/sbin`, `/lib`, or `/lib64`. After a package upgrade, daemons continue to run from deleted binaries. It also ignores the memory copy that `runc` makes of itself. The evidence shows the start time, the parent process, and the state of a deleted file. If a new file is at the same path, the process runs the old binary until a restart. If no file is at the path, the file was removed. The check reads `/proc/<pid>/maps` for deleted shared libraries with the same rule. `proc.preload` reads `/etc/ld.so.preload` and the `LD_PRELOAD` value in `/proc/<pid>/environ`. Only root can read the environment of other users. If the host has dpkg records, the evidence names the package that owns each preloaded library. A library that no package owns was put there by hand. edc checks the `/lib` and `/usr/lib` forms of the path and the target of a symlink.

`user.sudo_escape` reads the same sudoers files as `user.sudo_nopass`. It judges a command only if the `NOPASSWD` tag applies to it. The command must be in a fixed list of programs that can start a shell or run other commands. The list holds shells, editors, pagers, interpreters, and tools such as `find`, `tar`, `awk`, `env`, `systemctl`, and `docker`. An interpreter name with a version, such as `python3.12`, also matches. The rule must give no arguments or an argument with a wildcard (`*`, `?`, or `[...]`). Without arguments, sudo accepts any arguments. A wildcard matches a string that the user selects. The check does not judge a command with fixed arguments, a command with `""` as arguments, or a negated command (`!cmd`). edc expands `Cmnd_Alias` names. A digest before a command, such as `sha256:<digest> /bin/bash`, only fixes the content of the file. edc removes the digest and judges the command. If a rule uses a name that edc cannot expand, edc does not judge the rule, and a warning tells you the number. edc does not judge a rule that runs the command only as a user other than root, such as `(bob)`. Such a rule does not give a root shell. edc judges a rule that has no Runas field, or a Runas field with `root`, `ALL`, or `#0`. If a later item of the Runas field removes root, such as `(ALL, !root)`, edc does not judge the rule. edc assumes that a `Runas_Alias` name can hold root. edc does not read the `runas_default` setting. `NOPASSWD: ALL` is the finding of `user.sudo_nopass`, so this check does not report it again. The check does not see a command outside the list. It also does not check if a user can write to a script that a rule allows.

The account checks read `/etc/passwd`. If `nsswitch.conf` takes accounts from `sss`, `ldap`, `winbind`, `nis`, `nisplus`, or `hesiod`, a warning tells you that edc did not check those accounts.

Run it as root. Without root, edc cannot read the firewall, `/etc/shadow`, `/etc/sudoers`, or the homes of other users. These checks show `skip`, not `pass`.

On macOS, edc reads the accounts with `dscl` from the local Directory Services node (`/Local/Default`). It treats UID 501 and higher as user accounts. If the search path includes an LDAP or Active Directory node, a warning tells you that edc did not check those accounts. edc reads the Application Firewall (`socketfilterfw --getglobalstate`) and pf (`pfctl -s info`, `pfctl -s rules`). The Application Firewall filters inbound connections for each app. When it is on, an open DB or control port beyond loopback is a `warn`, not a `fail`. edc reads pf only as root. edc also reads the rules inside every pf anchor. If an anchor holds a rule with no condition, edc does not judge pf, because that rule can change how pf treats all inbound traffic. Anchor rules with an interface or an address, such as the Internet Sharing rules, do not change the result. Without root, edc cannot see the sockets of processes that other users own. If `net.exposed` and `net.ipv6_open` find no open port, they show `skip`, not `pass`. IP forwarding comes from `net.inet.ip.forwarding`. The checks that read `/proc`, `/sys`, `wtmp`, the journal, dpkg, cron, systemd units, or `/etc/shadow` show `skip` on macOS: `login.*`, `history.tampered`, `proc.*`, `net.reverse_tunnel`, `ssh.extra_sshd`, `file.pkg_modified`, `file.suid`, `file.root_exec`, `kernel.*`, `user.empty_pass`, `user.root_groups`, `docker.escape`, and `containerd.escape`.

On macOS, `persist.changed` reads `/Library/LaunchDaemons`, `/Library/LaunchAgents`, and `~/Library/LaunchAgents` of each login account. It also reads `/etc/periodic/daily`, `/etc/periodic/weekly`, `/etc/periodic/monthly`, and `/usr/lib/cron/tabs`. The other locations are `/etc/sudoers`, `/etc/sudoers.d`, `/etc/pam.d`, `/etc/ssh/sshd_config`, and `/etc/ssh/sshd_config.d`. edc also reads `/etc/profile`, `/etc/zshrc`, `/etc/zprofile`, and the shell start files of each login account. edc does not read `/System/Library`, because System Integrity Protection protects it. For each changed launchd plist, the evidence shows the program that the plist runs. edc reads `Program`, or the first entry of `ProgramArguments`, with `plutil`. If edc cannot read the plist, the evidence does not show the program. macOS has no dpkg and no `wtmp`. So the check does not look for package upgrades, and the evidence shows no login. App updates often rewrite launchd plists, so this check warns on many Macs. If you expect the changes, add `persist.changed` to `accept` in the `[audit]` table. Without root, edc cannot read `/usr/lib/cron/tabs` or the homes of other accounts.

`mac.sip` reads `/usr/bin/csrutil status`. `mac.gatekeeper` reads `/usr/sbin/spctl --status`. Both commands run without root. A command can be missing, end late, or print a line that edc does not know. Then the check shows `skip` with the reason. `spctl` can exit with a nonzero code when Gatekeeper is off. So edc reads the output before the exit code.

The firewall check reads `nft list ruleset`. If nft shows no input chain, it reads `iptables-save`. It follows the input rules in order, and jumps to other chains, to find what happens to a new TCP connection that no specific rule names. It does not judge a rule with a port, address, or interface condition. Thus a rule that accepts everything from one interface does not change the result. It also does not count a rule that drops only TCP as a default drop. The check sees only this host. A cloud security group can still block a port, so a `fail` means that the host itself does not block the port. `net.ipv6_open` reads the IPv6 input separately: the `ip6` and `inet` tables of nft, or `ip6tables-save`. Many hosts drop IPv4 and accept IPv6. The check gives a warning only if the host has a public IPv6 address. A ULA address, such as a Tailscale address in `fd7a::/48`, and a link-local address are not public.

The SSH checks read `sshd_config` and its `Include` files. The first value wins, as in sshd. The evidence shows each setting with its file and line. It also shows a later line that the first value overrides, because a change on that line has no effect. If the effective value is unsafe, the line also shows the recommended value and the reason. `ssh.forwarding` gives a warning for `GatewayPorts yes` or `clientspecified`, because a port that `ssh -R` opens then listens on all interfaces. If `AllowTcpForwarding` is `no` or `local`, sshd refuses `ssh -R`, and `GatewayPorts` is not judged. It also gives a warning for `PermitTunnel`, because `ssh -w` then makes a network device between the two hosts. `AllowTcpForwarding yes` is the default, so the check only shows its value. A `Match` block applies only to some connections, so edc does not read it. Run `sshd -T` to see the effective values.

To accept a known finding, add an `[audit]` table to `config.toml`:

```toml
[audit]
accept = ["net.ip_forward", "user.root_groups"]
allow_ports = [5432]
```

`accept` holds check names from the table above. `patch.reboot` moved to the `reboot` check of `edc check`. If `accept` still lists it, the config stays valid, and `edc audit` prints a note. `net.exposed` does not judge the ports in `allow_ports`, and a warning names them. An unknown check name or a port outside 1 to 65535 makes the config invalid.

An accepted finding stays in the report. It shows as `skip`, and its summary starts with a marker such as `accepted (fail)`. The marker follows the language setting. In JSON, `metrics.accepted` is `true`, and `metrics.accepted_status` holds the original status. An accepted finding does not change the exit code.

If you run `sudo edc audit`, edc reads the config file of root, for example `/root/.config/edc/config.toml`. Put the `[audit]` table in that file.

`edc audit` does not match package versions against CVEs. It does not scan the whole file system, and it does not fix a finding.

## Service view (Linux)

`edc svc <unit>` shows one systemd service on one screen. It reads the unit state, the processes, the fds, the sockets, and the journal. It does not start, stop, or reload the unit.

```bash
sudo edc svc nginx
sudo edc svc -v nginx.service   # add the process rows, the fd rows, the sockets, and the journal lines
sudo edc svc --json - nginx     # one result for each view
```

Put the options before the unit name. `nginx` and `nginx.service` give the same unit. edc accepts letters, digits, and `:_.@-` only, and it refuses other unit types such as `.timer` or `.socket`.

| Result | Pass | Warn | Fail |
|---|---|---|---|
| `svc.state` | the unit is active, with no restart | the unit is active but restarted, or it is in a different state | the unit failed, or systemd cannot load it |
| `svc.processes` | edc lists the processes in the unit cgroup, with CPU% and RSS | | |
| `svc.fd` | each process uses less than 80% of its soft fd limit | a process uses 80% or more of its limit | |
| `svc.listen` | edc lists the TCP and UDP sockets that the unit processes own | | |
| `svc.journal` | the journal has no error line for the unit | the journal has error lines, and edc shows the last 5 | |

The process list shows the main process first and 10 rows at most. The count and the RSS include all processes in the unit cgroup.

Run it as root. Without root, edc cannot read the fds of other users, the socket owners, or the full journal. These results show `skip`, not `pass`. A unit with no process shows `skip` for the process views.

A socket that only systemd holds (socket activation) does not belong to a unit process. edc does not show that socket.

On macOS, or on Linux without systemd, `edc svc` shows one `skip` and exits with 0. If the unit does not exist, edc writes an error and exits with 1. A `fail` result also gives exit code 1. A usage error gives exit code 2.

### Service list

Run `edc svc` without a unit to list the services. The failed services come first. Then come the services that start or wait to restart, and then the services with restarts. The services that are not running stay out unless you add `--all`.

```bash
edc svc               # the list; a terminal opens it as a screen
edc svc --all         # also the services that are not running
edc svc --json -      # the list in metrics.services
```

In a terminal, the list refreshes every 2 seconds. Use `↑`/`↓` to select a service, `Enter` to open it, and `Esc` to go back. `/` filters by name, `f` shows only the failed services, `a` switches `--all`, `r` reads the list again, and `q` quits. An open service shows the same results as `edc svc -v <unit>`, and `r` reads it again.

In a pipe or with `--json`, edc prints one `svc.list` result and a table. A failed service makes the result `fail` and the exit code 1. A service that starts or waits to restart makes it `warn`. edc reads the list without root, but an open service needs root as above.

<a id="container-view-linux"></a>
<a id="container-view-linux-and-macos"></a>

### launchd jobs (macOS)

On macOS, `edc svc` reads launchd jobs instead of systemd units.

```bash
edc svc                          # running jobs and failed jobs, failed first
edc svc --all                    # also the Apple jobs, the open apps, and the idle jobs
edc svc com.example.sync         # one job
sudo edc svc com.example.daemon  # a system daemon
```

The list comes from `launchctl list`. A job that is not running and ended with a positive exit code is failed, as in `check`. A job that ended by a signal is not failed. By default the list leaves out the `com.apple.*` jobs, the open apps (`application.*`), and the jobs that are not running and ended with code 0. A failed job always shows.

For one job, edc looks in the `gui/<uid>`, `user/<uid>`, and `system` domains, and starts with `system` when you run it as root. It shows three results:

- `svc.state`: the state, PID, run count, and last exit from `launchctl print`, with the plist, the program, and the arguments. Secret arguments are hidden. A job that is not running and ended with a positive exit code fails.
- `svc.process`: CPU, memory, open fds, and listening ports of the running process. `next` is `edc proc <pid>`.
- `svc.log`: the last 20 lines of the file in `StandardErrorPath`, or else `StandardOutPath`. If the job sets neither, `next` is a `log show` command for the unified log.

[Collection coverage in observe commands](observe-collection.md) describes the `Collection:` line of this output, and [One-shot observation output](observe-output.md) describes how the output fits the terminal width.

## Process view (Linux and macOS)

`edc proc <pid|name>` shows one process on one screen. It reads only and changes nothing.

```bash
edc proc 1234
sudo edc proc nginx      # if several processes are named nginx, edc lists them, highest CPU use first
edc proc -v 1234         # the full command line
```

| Result | Shows | Warns when |
|---|---|---|
| `proc.process` | PID, name, user, uptime and start time, command line, parent, working directory, threads, and on Linux the executable, its dpkg package, and the login session | the process is a zombie (`next` points at its parent) or waits for I/O in D state |
| `proc.resources` | CPU over 0.5 seconds, memory and RSS | |
| `proc.fd` | open fds by type, against the soft limit on Linux, and deleted files that the process still holds | 80% or more of the fd limit is in use |
| `proc.sockets` | listening ports, connections by state, and the peers with the most connections | 10 or more connections are in `CLOSE_WAIT` |
| `proc.cgroup` | the cgroup v2 path, memory use against `memory.max`, OOM kills, and CPU throttling. Linux only. | memory use is 80% or more of `memory.max`, or the cgroup had an OOM kill |

The command line hides secret options and URL credentials with the same rule as `edc listen`. Without `-v`, edc shows one line of 200 characters. If the command line is longer, the line keeps its start and its end, with ` … ` between them. Then `metrics.command_truncated` of `proc.process` is `true` in JSON, and `next` is `edc proc -v <pid>`. Peers of a connection to a listening port of the process are grouped by address, and the peers of an outgoing connection by address and port. On Linux, edc reads `/proc/<pid>` and the TCP table of the network namespace of the process, so a container process shows its own connections. On macOS, edc reads the fds and sockets with `lsof`. Without root, the fds and sockets of another account show `skip`. A deleted file keeps its disk space until the process closes it. The memfd and `/dev/shm` files are not counted. At the end, edc checks that the process still has its PID. On Linux, edc keeps `/proc/<pid>` open while it reads. On macOS, edc compares the start time from `kern.proc.pid`, in microseconds. If the process ended in that time, edc shows no result and exits with 1, because its details are incomplete or come from another process. A process that became a zombie in that time also counts as ended. If you give a PID, edc does the first check before the CPU sample. If you give a name, edc does it after the sample and compares the start time of the sample. So with a name, edc cannot tell a process that took the PID in the same clock tick on Linux, or in the same second on macOS.

On Linux, `proc.process` also shows where the process came from. `exe` is the executable. `package` is the dpkg package that has this file, and the last time that dpkg installed or upgraded the package. edc takes this time from the modification time of the file list of the package in `/var/lib/dpkg/info`. If no package has the file, the line shows `none`. A host without dpkg shows no `package` line. `session` is the login session that started the process. edc reads the user, the remote host, the service, and the start time from `/run/systemd/sessions`. If the user logged out and the process still runs, the line tells you. A process outside a login session, such as a system service, shows no `session` line.

[Collection coverage in observe commands](observe-collection.md) describes the `Collection:` line of this output, and [One-shot observation output](observe-output.md) describes how the output fits the terminal width.

## Scheduled jobs (Linux and macOS)

`edc jobs` lists the scheduled jobs and the result of their last run. It changes nothing.

```bash
edc jobs
sudo edc jobs -v   # every job, also the user crontabs and the launchd daemons
```

| Source | Read from | Result of the last run |
|---|---|---|
| `jobs.timers` (Linux) | the active systemd timers, and `systemctl show` of each timer and its service | The `Result` of the service. A result other than `success` fails, and `next` is `journalctl -u <service>`. A service that never ran has no result. |
| `jobs.cron` (Linux) | `/etc/crontab`, `/etc/cron.d`, the user crontabs in `/var/spool/cron`, and `/etc/cron.{hourly,daily,weekly,monthly}` | None. cron does not record it. |
| `jobs.launchd` (macOS) | the plists with `StartInterval` or `StartCalendarInterval` in `/Library/LaunchDaemons`, `/Library/LaunchAgents`, and `~/Library/LaunchAgents` | The last exit status from `launchctl list`. A positive exit code fails. A job that ended by a signal does not fail, as in `check`. |

A failed job comes first and makes the exit code 1. If a job failed, the default output shows only the failed jobs. Use `-v` to see all jobs. Without root, the user crontabs are not read, and `launchctl list` shows only the agents of your session.

[Collection coverage in observe commands](observe-collection.md) describes the `Collection:` line of this output, and [One-shot observation output](observe-output.md) describes how the output fits the terminal width.

## Container view (Linux and macOS)

`edc ctr <container>` reads one container through the Docker Engine API over a Unix socket. It runs no Docker CLI command. It does not change target state.

```bash
edc ctr web
edc ctr -v 0123456789ab
edc ctr --json - web
edc ctr --collector-image edc-collector:local web
```

Set `DOCKER_HOST` to an absolute Unix socket URL to select a socket. edc chooses the socket in the same order as the docker CLI: `DOCKER_CONTEXT`, `DOCKER_HOST`, the current context of `docker context use`, and then the default socket. Set `DOCKER_CONTEXT=default` to ignore `DOCKER_HOST`. edc reads the endpoint of a context from `~/.docker/contexts`, or from `$DOCKER_CONFIG/contexts`. OrbStack gives its socket only in this way. A context or `DOCKER_HOST` with a TCP, SSH, or TLS endpoint gives an error. edc reads no credential files. The default socket on Linux is `/var/run/docker.sock`. On macOS, it is `~/.docker/run/docker.sock` when that socket exists, and otherwise `/var/run/docker.sock`.

The detail also shows the mounts of the container. For a container that `docker compose` made, it shows the compose project too. `ctr.mounts` has one line for each mount: `source → destination · type · rw`. A tmpfs has no host path, so its line shows `tmpfs` as the source. For a named volume, the line shows the name and the host path that Docker made. A bind mount of `docker.sock` has a mark, because that container can control Docker on the host. The mark does not change the status, because monitoring and proxy tools use this mount often. `ctr.compose` shows the project, the service, the directory where `docker compose` ran, the compose files, and the Compose version. edc reads them from the labels that Compose sets when it creates the container. The labels do not change after that, so the files can be in another place now. A container that Compose did not create has no `ctr.compose` line. With `--json`, the metrics of `ctr.mounts` and `ctr.compose` have the same values.

The command sends read-only GET requests for normal inspection. It supports Docker API versions 1.41 through 1.51. Each request has a five-second limit. The default command deadline is 15 seconds.

By default, edc uses Docker Engine API data only. Add `--collector-image <local-image>` to a detail request for extra Linux metrics. The image must exist on the selected daemon. edc checks its immutable image ID, Linux platform, daemon architecture, and protocol label. edc does not pull, build, or publish the image. List refreshes never create a helper. Press `Enter` to open a detail. Press `r` to read that detail again.

The helper runs on the daemon host. A macOS client can read a Linux daemon VM through its Unix socket. The daemon must use rootful Linux and cgroup v2. The helper runs as UID 0. It drops all capabilities, then adds only `SYS_PTRACE` and `DAC_READ_SEARCH`. It uses the host PID and cgroup namespaces. It uses network mode `none`, a read-only root file system, and Docker log driver `none`. It never uses `SYS_ADMIN`, privileged mode, a Docker socket mount, or a host root mount.

The helper mounts `/sys/fs/cgroup` read-only. It mounts one validated container log file read-only for `json-file` or `local` drivers. It reads file metadata only. It does not read log contents. The collector rejects rootless daemons, user namespace modes, and cgroup v1. LSM or Enhanced Container Isolation policies can deny the requested access. edc does not widen permissions or retry with extra capabilities.

The collector sends JSON through the attach stream. It writes no metric history to a database, file, or Docker log. The Docker Engine retains the local image and temporary helper metadata or events. Successful cleanup removes the helper container. If cleanup fails, the report shows the helper name and ID. Inspect that ID before manual removal.

Each collector metric has a status and a reason when collection is incomplete or unavailable. API results remain visible if the helper fails. FD metrics show counts and soft limits for target cgroup processes. Listener metrics show TCP and UDP sockets that match target process FD inodes. The helper does not infer IPv6 wildcard coverage or accept queue limits. OOM counters cover the container cgroup lifetime. The helper uses `fstat` for an eligible log file and does not read its contents. If the container has no process, FD, listener, and OOM metrics are unavailable. The helper can still report an eligible log file size.

Build one helper binary per target architecture. Run these commands from the repository root:

```bash
make collector-build COLLECTOR_ARCH=amd64
make collector-build COLLECTOR_ARCH=arm64
```

The target builds only a local binary. It does not build, pull, or publish an image. `collector.Dockerfile` uses `scratch` and the selected binary. Set `arch` to match the daemon. This command creates a temporary context with only the Dockerfile and binary:

```bash
set -eu
arch=amd64
collector_context="$(mktemp -d)"
trap 'rm -rf "$collector_context"' EXIT
mkdir -p "$collector_context/bin"
cp collector.Dockerfile "$collector_context/"
cp "bin/edc-collector-linux-$arch" "$collector_context/bin/"
docker build --platform "linux/$arch" --build-arg "TARGETARCH=$arch" \
  -f "$collector_context/collector.Dockerfile" -t "edc-collector:$arch" "$collector_context"
```

For an arm64 daemon, set `arch=arm64`. Use the tag that matches the daemon. Run the helper only for a detail request:

```bash
edc ctr --collector-image edc-collector:amd64 web
edc ctr --collector-image edc-collector:amd64 --json - web
```

Live daemon validation of the required capabilities and mounts is unverified. Get user confirmation before a live test. Show the Unix socket, local image ID and protocol label, target container ID, capabilities, exact mount sources, helper name, and cleanup target.

`ctr.processes` reads the Docker top API with `ps -eo pid,pcpu,rss,args`. The busybox `ps` in the OrbStack VM rejects `pcpu`. Then edc asks again for `pid,rss,time,etime,args`, and computes the CPU percent from the CPU time and the elapsed time, to the second. If the daemon rejects the columns for another reason, `ctr.processes` shows the error.

Missing API fields show an unavailable reason. A missing value does not become zero. Partial limit data stays visible. If every resource limit field is unavailable, `ctr.limits` shows `skip`. Any collector OOM values remain visible.

The list puts failed containers first, then containers that need attention, then containers with restart history. It omits containers that exited with code 0 unless you add `--all`.

```bash
edc ctr
edc ctr --all
edc ctr --json -
```

The list sends one version request and one list request. It sends one inspect request per listed container and two stats requests per container whose status is `running`. Each stats phase uses up to four concurrent requests. The list waits one second between phases to calculate CPU use. It does not request logs, process rows, or writable layer size. It never creates a helper, even when you set `--collector-image`.

The list shows CPU percent, raw memory use and configured limit, memory percent, and current PIDs. An unknown value shows `n/a`. A stopped container shows `—`. A configured unlimited memory limit shows `∞`. Memory use keeps Docker's raw `memory_stats.usage` value. It does not subtract cache. At wider widths, the list adds network I/O, block I/O, restart count, uptime, and image when each column fits. The terminal screen uses the same keys as `edc svc`. Press `Enter` to open a container. Press `Esc` to return.

In a pipe or with `--json`, edc prints one `ctr.list` result and a table. A failed container makes the result `fail` and the exit code 1. A container that restarts, pauses, is unhealthy, or was only created makes it `warn`. Socket permission errors show `skip`.

## Recent host changes (Linux)

`edc changes` lists the changes on a Linux host in a time window. It reads package logs, the mtime of the files under `/etc`, and the systemd unit state. It changes nothing, and it sends nothing over the network. It ends in less than one second.

```bash
edc changes                     # the last 24 hours
edc changes --since 2h          # the last two hours
edc changes -v                  # all rows, not only the newest 50
edc changes --json -            # all changes in metrics.events
```

The output starts with one result for each source. A merged table follows, with the newest change first.

| Result | Source |
|---|---|
| `changes.packages` | `/var/log/dpkg.log`, `/var/log/dnf.rpm.log`, `/var/log/yum.log`, and their uncompressed, `.gz`, or `.zst` rotated files |
| `changes.etc` | the mtime of each file and symlink under `/etc` |
| `changes.services` | the latest start of each service unit and its restart count |

If a boot is in the window, the table shows one `boot` row. That row holds the services that started during the boot.

If edc cannot read a source, the result is `skip` with the reason. A `skip` does not mean that nothing changed. Run it as root to read all sources. Without root, edc cannot read some directories under `/etc` and some package logs.

`edc changes` reads `.gz` and `.zst` rotated logs. It does not decompress other formats, such as `.xz` or `.bz2`. If one of those logs is newer than the window start, edc shows a warning. It reads the mtime under `/etc`, not the file content, so it does not show the change inside a file. systemd keeps one start time for each unit, so a unit that restarted several times shows its latest start and the restart count. The `/etc` walk stops after 20000 entries and shows `warn`. edc does not run `dnf history` or `journalctl`.

[Collection coverage in observe commands](observe-collection.md) describes the `Collection:` line of this output, and [One-shot observation output](observe-output.md) describes how the output fits the terminal width.

## Kernel and systemd events (Linux)

`edc events` reads the kernel log and the systemd journal for a time window. It finds failure signals and puts them in time order. It changes nothing, and it sends nothing over the network.

```bash
sudo edc events                 # the last 6 hours
sudo edc events --since 48h
sudo edc events -v              # add the events behind each result and the timeline
sudo edc events --json -        # one result for each category
```

| Result | Fail | Warn |
|---|---|---|
| `events.window` | | |
| `events.oom` | the kernel killed a process for memory | |
| `events.disk_io` | a disk or a file system reported an I/O error | |
| `events.fs_readonly` | a file system went read-only or shut down | |
| `events.lockup` | a CPU stayed in a soft or hard lockup, RCU reported a stall, or a workqueue locked up | |
| `events.oops` | the kernel reported a `BUG`, an `Oops`, a general protection fault, or a panic | the kernel issued a `WARNING`, or the kernel is tainted `D`, `L`, `M`, or `B` with no oops in the window |
| `events.link` | a network link went down and did not come back up | a link went down and came back up |
| `events.units` | the last event of a unit is a failure result | a unit failed and restarted, or restarted 3 times or more |
| `events.failed_units` | a unit is in the failed state now, also when it failed before the window | |
| `events.journal_errors` | | the journal has error lines (priority `err` or higher) in the window. The evidence counts them by unit and shows the latest line of the 10 busiest units |
| `events.segfault` | | a process stopped on a segfault or a general protection fault |
| `events.hung_task` | | a task stayed blocked for longer than the hung task limit, 120 seconds by default |
| `events.hardware` | | a device or the firmware reported an error: a `CRIT`, `FATAL`, or `DEAD` event of a MegaRAID (PERC) controller, an uncorrected PCIe AER error, a fatal or recoverable APEI error, or an uncorrected EDAC memory error |
| `events.clock` | | the wall clock jumped 1 second or more |

`events.window` names the window and the sources. With `-v`, it also shows the 50 most recent signals of all categories in time order. Each other result shows its count, its latest event, and up to 20 recent events.

`events.failed_units` asks `systemctl list-units --state=failed` for the state now, so a unit that failed two days ago and stays failed appears with the default 6-hour window. `events.journal_errors` reads `journalctl -p err` for the window and groups the lines by `_SYSTEMD_UNIT`, or by the syslog identifier when a line has no unit. It leaves out kernel lines, because the kernel categories read them. An error line is a clue, not a failure, so this result warns. Without root or the `adm` or `systemd-journal` group, journalctl shows only your own lines, and the result shows `skip`. On a host without systemd as PID 1, `events.failed_units` shows `skip`.

`events.oops` also reads `/proc/sys/kernel/tainted`. The flags `D`, `W`, `L`, `M`, and `B` say that the kernel had an oops, a warning, a soft lockup, a machine check, or a bad page since boot, also when the log of that moment lies outside the window. The result shows the flags as evidence. Module flags such as `P`, `O`, and `E` appear in the evidence, but they do not change the result.

The kernel signals come from the journal entries of the kernel. If the journal has no kernel entry in the window, edc reads `/dev/kmsg`. `/dev/kmsg` holds the current boot only. The unit and clock signals come from the journal entries of PID 1. A clock jump counts only when the wall clock and the monotonic clock differ by 1 second or more, and by more than 0.1% of the time between two entries. Thus NTP slew does not count.

Run it as root, or as a member of the `adm` or `systemd-journal` group. Without that access, journalctl shows only your own entries, and `kernel.dmesg_restrict` can block `/dev/kmsg`. These results show `skip`, not `pass`. If journalctl is not installed, `events.units` and `events.clock` show `skip`.

edc reads at most 20000 journal entries, 32 MiB of journal output, and 100000 `/dev/kmsg` records. If it hits a limit, `events.window` gives a warning.

`edc events` does not show the full log. It does not follow new entries, and it does not read application logs.


### macOS

On macOS, `edc events` reads the jetsam and panic reports in `/Library/Logs/DiagnosticReports` and its `Retired` folder. ReportCrash writes these reports. edc selects a report by the `bug_type` in its first line, not by its file name.

| Result | Fail | Warn |
|---|---|---|
| `events.window` | | |
| `events.panic` | the kernel panicked | |
| `events.jetsam` | | jetsam killed a process. The evidence shows the reason, the resident memory, and the largest process |

A jetsam kill with the reason `per-process-limit` means that one process went above its own memory limit. That is frequent on macOS, so this result warns. An admin account can read the reports. If edc cannot read the folder, `events.window` shows `skip`. The unified log does not keep the kernel `memorystatus` lines, so edc does not read it.

## Current scope

`top`, `info`, `doctor`, and the single network probes support Linux and macOS.

On Linux, `edc` reads `/proc`, `/sys`, `ip`, `ss`, `ping`, `traceroute` or `tracepath`, and `/etc/resolv.conf`. If `resolvectl` exists, `edc` adds `resolvectl status` as evidence.

On macOS, `edc` uses a system command adapter. Linux and macOS run `capture`. `quality` runs `networkQuality` on macOS and a built-in responsiveness test on Linux. Both report `download_bps`, `upload_bps`, `responsiveness_rpm`, and `base_rtt_ms` when the run measured them; a missing value is left out. The config URL defaults to Apple's `https://mensura.cdn-apple.com/api/v1/gm/config`; `--server` or `defaults.quality.server` replaces it. An empty `server` keeps the default.

Every diagnostic command keeps to read-only inspection. `edc` runs no automatic repair, such as a DNS flush, an interface reset, or a firewall change. `edc log` writes its output, rotation archives, and lock file. `edc top --write` writes a SQLite database and its WAL files. `edc ai` writes `ai-resets.jsonl` and `ai-claude.json`, and it calls the Claude usage API.


## Listening ports

Use `listen` to inspect open ports separately from the host overview. Add `--unix` or `--all` for unix sockets, or repeat the observation with `--watch`. In an interactive terminal, `edc listen` opens a socket browser by default. Use `-B` for one-shot output. [Browse listening sockets](listen-browse.md) describes the keys and the `listen.browse` setting.

```bash
edc listen
edc listen --full
edc listen --watch -i 0.5 --duration 10s
```

A row holds the sockets that have the same port, protocol, process, binding scope, and container. Only the address and the PID can differ. For example, `sshd` on `0.0.0.0` and on `::` shows as one row with `0.0.0.0, ::`. A loopback socket and a socket on all addresses do not share a row. Unix sockets always have their own rows. The ADDRESS column has the width of the longest single address. If the addresses of a row do not fit, the other addresses go on the next lines below the first address. `-v` joins the user, fd, and queue values of the row, so the number of rows does not change. In color, the address and the scope are yellow for all addresses, cyan for a specific address, and gray for loopback. `--json` and the change lines of `--watch` still give one entry for each socket. With `--redact`, the ADDRESS column has the width of the hidden addresses, so the columns stay aligned.

`--full` adds a gray line below each row. The line shows the working directory and then the command line of the process, so you can tell apart several `node` or `python` servers. If the processes of one row have different lines, the row shows each line, and each line starts with its PID. For `node`, `python`, `ruby`, `perl`, and `php`, the line starts with the script name. In a terminal, the line is cut at the screen width, so the command line loses its end first. The values of options such as `--password`, `--token`, and the redis `--requirepass` and the password in a URL show as `***`. With `--json`, `edc listen` includes `args` and `cwd` when edc can read them. Without root, edc cannot read the processes of other accounts on macOS, or their working directories on Linux. `--full` does not work with `--watch`.

If a container publishes the port, the row also shows the container and its command after `→`, for example `OrbStack Helper (9378) → pg: docker-entrypoint.sh postgres`. The table cuts the command after 40 characters. If edc cannot read the command, the row shows only the container name. For example, the container can stop after edc lists it. OrbStack and `docker-proxy` open a published port on the host for the container, so the process of the socket is not the server. edc asks the Docker Engine for the published ports, and finds the socket with the same protocol, port, and host address. `--full` adds the port in the container, the image, and the whole command. edc finds the Engine socket in the same way as `edc ctr`. If edc cannot reach the Engine, the row shows only the process, and `--json` gives the reason in `container_error`. A port that no container publishes, such as a port that OrbStack opens for itself, shows only the process.

If `tailscaled` runs, edc also reads its `tailscale serve` configuration from the local socket. A `tailscaled` socket on a Tailscale address shows the target after `→ serve`, for example `tailscaled (2661211) → serve http://127.0.0.1:8080`. The socket that receives the traffic shows the Tailscale port after `← tailnet`, for example `web (812) ← tailnet :443`. Thus a loopback service that the tailnet can reach does not look private. If Funnel opens the port to the internet, the word is `funnel` in place of `serve` or `tailnet`. Enter in the browser shows each port, its kind, and its target. On macOS, the Tailscale app does not show its sockets, so only the receiving socket has the label. edc does not read Tailscale Services (`svc:`). If edc cannot read the configuration, the rows show no label, and `--json` gives the reason in `tailscale_serve_error`.
