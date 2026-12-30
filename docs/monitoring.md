**English** | [한국어](monitoring.ko.md) · [Back to README](../README.md)

# Live resource monitoring

[Top thresholds](#top-thresholds) · [Top dashboard](#top-dashboard) · [Top events](#top-events) · [Top JSON output](#top-json-output) · [Serve top to other hosts](#serve-top-to-other-hosts) · [Filter processes in top](#filter-processes-in-top) · [AI tool usage](#ai-tool-usage) · [Read logs](#read-logs) · [Read files](#read-files) · [Search logs](#search-logs) · [Find files](#find-files)

![Live resource dashboard](media/top.png)

Screen rendered with synthetic demo data using the current UI renderer.

## Top thresholds

`edc top` uses two colors. Yellow is a warning. Red is a risk. A normal value keeps the terminal color, so a color marks only a value that needs attention.

The table colors load, `usr%`, `sys%`, `i/o`, and `mem_%`. `edc top --group` uses the same thresholds. The dashboard colors these values and also `hot core`, `await`, `err`, `drop`, and the pressure values.

The load thresholds follow the core count of the host.

| value | warning | risk |
|---|---|---|
| load | 0.7 × cores | 1.0 × cores |
| usr%, sys% | 70 | 90 |
| i/o | 10 | 25 |
| mem_% | 90 | 95 |
| await | 20 ms | 50 ms |
| err, drop | 1/s | 50/s |
| psi | 10 | 25 |
| hot core | 90 | — |
| process READ, WRITE | 10 MB/s | 50 MB/s |

`hot core` shows the usage of one core, so it gets a warning at 90 and no risk level. A host with many cores keeps room when one core is full.

The process panel colors `READ` and `WRITE` with the thresholds above. It colors `iowait` in the `STATE` column yellow. It colors the CPU total of a process group red at 80%, the level of one busy core. A process group holds the processes that have the same name and the same working directory. If one name runs in two or more directories, the group name adds the last part of the directory, for example `rustc · wt-a`. Thus two builds in different worktrees show as two groups.

The dashboard gives no color to `iops`, `busy%`, `swap/s`, `steal%`, `blocked`, `queue`, the byte, packet, and TCP rates, and the `signal` column. These values have no threshold, or they show the level without a color. Aggregate `busy%` goes above 100 on a host with more than one busy disk, so a fixed threshold gives a wrong signal. The `cores` bar shows the level with `.`, `:`, `*`, and `#`.

To remove the colors, set `NO_COLOR`. A pipe or a file gets no colors.

`edc info` draws a bar for each disk. The bar uses the same thresholds as `mem_%`. One block is 5 percent. The bar shows the level without color, so a pipe keeps the information.

`edc info` counts the disk usage as the total minus the available space. On macOS, several APFS volumes share one container, so the `Used` column of a single volume misses the space that the other volumes take.

`edc info` lists only a file system that uses a storage device. It hides `tmpfs`, `overlay`, and the read only images that `snap` mounts. These use memory, or they count the same disk a second time. A loop device stays in the list, so a disk image that you mount yourself shows.

On macOS, `edc` reads the memory usage from the Mach `host_statistics64` call. It subtracts the free, speculative, and inactive pages. This matches `MemAvailable` on Linux. The `PhysMem` line of `top` includes the cache, so it stays above 97 percent.

## Top dashboard

If stdin and stdout are terminals, `edc top` opens a full-screen dashboard. The dashboard needs no `--count` limit.

| key | action |
|---|---|
| `q` | quit |
| `p` | pause and resume |
| `+` | make the interval longer |
| `-` | make the interval shorter |
| `1`, `c`, `m`, `d`, `n` | switch to all, CPU, memory, disk, or network columns. `1` is the first view. |
| `s` | switch to pressure columns |
| `o` | rank the process panel by CPU, `MEM`, or I/O. Press again to change the rank. The fourth press, or a view key, returns to the rank of the view. |
| `v` | Return to the box screen. |
| `f` | Open the signal view. Press again to select a process candidate. If a filter is active, open the process view. |
| `Tab` | Switch between history and process selection. |
| `?` | Open help. Use arrows to scroll. Press `Esc` to return. |
| `/` | type a process filter: a command name or a PID, comma-separated |
| `i` | Open a box with the interfaces and their traffic. Press `Space` to check an interface, `a` for all, or `p` for physical. `Enter` applies the selection from the next sample. While `-w` records, the key is off. |
| `Esc` | Go back one step. Esc closes help, a list, or process selection. Then it closes the detail or peaks panel, returns to the live row, drops the rank from `o`, and returns to the first view. Last, it clears the process filter. |
| `↑`, `↓`, `PgUp`, `PgDn`, `End` | select an earlier row, move one screen, or return to the live row |
| `Enter` | Show time details. If process selection is active, focus the selected PID. |
| `h` | show the load, CPU, iowait, and memory peaks from the last 60 seconds, each with its time |
| `e` | Open the event list. Use arrows to select an event. Press `Enter` to go to its start. Press `e` or `Esc` to return. |
| `[`, `]` | Go to the start of the previous or next event. |

The `signal` column shows the highest-priority host warning and the number of other warnings.

On Linux, the `signal` column shows `blocked N` when `i/o` is at the warning level and 4 or more tasks wait for I/O. macOS has no `i/o` value. The `U` state also covers page-in waits, so macOS shows `blocked N` when 4 or more processes are in the `U` state and `await` is at the warning level or the memory pressure level is `warn` or `critical`. On macOS, the `signal` column also shows `mem pressure warn` or `mem pressure critical` when the kernel raises the memory pressure level. A process group also gets a warning when its CPU total is 80% or more, or its I/O total is 50 MB/s or more. The warning shows the name and the process count, for example `gm (200) 100%`. Only the disk view calculates the I/O total, so the I/O warning of a group shows only in the disk view.

Network errors and drops count as a warning from one per second. Use the network view for packet counts.

The network values add the counters of all interfaces except loopback. On Linux, edc reads the interfaces of its own network namespace. On macOS, it reads the interfaces that are up. A bridge, a veth pair, or a tunnel also counts, so one packet can count on two or more interfaces. edc subtracts the counters of each interface separately. An interface that appears or disappears between two samples adds nothing to that interval.

Use `--interface` to add only some interfaces. Write interface names, glob patterns, or `physical`, separated by commas. `physical` selects the interfaces with a device under them. On Linux, `/sys/class/net/<name>/device` exists for these interfaces. `physical` leaves out bridges, veth pairs, bonds, VLANs, and tunnels, so a packet counts once on the NIC. `all` adds every interface, and it is the default.

```bash
edc top --interface physical
edc top --interface eth0,ens5
edc top --interface 'en*' --json -
```

The selection applies to the table, the dashboard, JSON, `--write`, and the device-side drops in the `n` view. If an interface name does not exist when edc starts, edc exits with code 2. If a glob or `physical` matches no interface, edc shows a warning. Until an interface that matches appears, the byte and packet rates stay at 0, `err` and `drop` show `—`, and JSON sets `network_health_supported` to `false`. With `--interface`, each JSON sample adds `interface_filter` and `interfaces`. `interfaces` holds the values of each selected interface with traffic in that interval. `edc history list` shows the selection in the `INTERFACES` column.

Set `defaults.top.interface` in the config file to use the same selection every time. `physical` is not available on macOS. There, edc shows a warning and adds every interface, so one config file can serve Linux and macOS hosts.

If you select an earlier row, collection continues. Press `End` to follow the latest row.

If collection fails, the dashboard keeps the last row and retries at the next interval.

The default table follows the terminal width. If the terminal is wider than 80 columns, the table adds columns in this order:

| terminal width | added columns |
|---|---|
| 84 | hot core |
| 96 | disk IOPS and `await` |
| 110 | packet in/out |
| 120 | network errors and drops |
| 125 | disk `busy` |
| 143 | CPU, memory, and I/O pressure (`psi`) |
| 149 | memory swap out (`swap`) |
| 161 | listen queue overflows (`listen`) and softnet drops (`soft`) |
| 167 | conntrack usage (`ct%`) |

The `signal` column gets 13 to 16 characters. That is room for at least one warning and the number of the other warnings. The other columns share the remaining width, so the table fills the terminal. The title line also adds the OS name, the memory size, and the CPU model when the terminal has room. The right edge of the title shows the view and `live` or `history`. It adds the edc version when the terminal has room. If the terminal becomes narrower, the table removes those columns immediately.

If the terminal has fewer than 80 columns, the overview shows CPU, memory, load, and signals. Other views omit columns that do not fit.

The minimum terminal size is 24 columns and 8 rows. Help supports scroll on small terminals.

Use `--split` to show several views at the same time. Each view gets a box with its own table of recent samples.

`--split` takes a list of names: `cpu`, `mem`, `disk`, `net`, and `psi`. Boxes appear in the order that you write them. `--split` without a list shows all five boxes. `--split none` starts with a single view.

Write each name once. An empty value, an unknown name, or a repeated name stops the command with exit code 2.

Set `defaults.top.split` in the config file to start the dashboard with the same list every time. The value uses the same syntax as `--split`. A `--split` option on the command line has priority over the config value.

The boxes keep the order of the list. The layout uses the smallest number of rows that fit the terminal width. It then divides the boxes so that the widest row is as narrow as possible. All rows share the height equally.

Every box omits the `signal` column. One line below the boxes shows the signals of the selected time. If the cpu box is on the screen, the mem and psi boxes omit `load`. If the mem box is on the screen, the psi box omits `mem%`. Only the first box in each row shows the `time` column. The other boxes in that row use the same times. The detail, peaks, and process panels appear below that line, as in the single view.

All boxes share the selected row. The arrow keys, `PgUp`, `PgDn`, and `End` move all boxes together. `PgUp` and `PgDn` move by the number of data rows in one box.

Press `1`, `c`, `m`, `d`, `n`, or `s` to leave the box screen. Press `v` to return.

Each box needs at least 3 data rows. If a box has fewer rows, the dashboard shows the first box as a single view. The status line explains this. A box that is wider than the terminal drops its last columns.

If the optional columns, such as `steal%` and `retr/s`, add a row of boxes, the boxes omit these columns.

A terminal with 80 columns and 24 rows shows only the CPU view for `--split`. At 80 columns, all five boxes need about 33 rows.

On macOS, the dashboard omits the `psi` box and shows a notice. The mem box shows the macOS memory pressure level. The config file can still list `psi`, so one file works on both systems.

`--split` works only in the dashboard. If you add `--split` to a run that prints the table, the command exits with code 2. That includes `--count`, `--json`, a pipe, and `NO_COLOR`. The same applies to `--process`. The config value does not stop those runs. With `--process`, the process view stays.

Use `--view` to choose the first view. The names are `all`, `cpu`, `memory`, `disk`, `network`, `pressure`, and `split`. `Esc` returns to this view. Set `defaults.top.view` to start with the same view every time.

Use `--panels` to keep panels below the table. The list takes `cpu`, `mem`, `disk`, `net`, `psi`, `ai`, and `events`, comma-separated. `none` removes all panels.

- `cpu`, `mem`, `disk`, and `psi` show three lines for the selected row: a summary, the peaks of the last 60 seconds, and the three processes that use the resource most. The process list on the right uses one order only, so these panels show the top processes of each resource. The `disk` panel makes edc read the I/O of each process. The `psi` panel shows the processes that wait for I/O. On macOS, edc does not collect PSI, so the `psi` panel has one line.
- `net` shows the network limits of the selected row. On macOS, edc does not collect these values, so the panel has one line.
- `ai` shows the Claude and Codex usage limits, as `edc ai` does. edc checks the limits every minute.
- `events` shows the newest events.

The first panel in the list gets space first. If a panel does not fit, the dashboard hides the full panel and shows `+net hidden` in the status line. A smaller panel later in the list can use the rows that are left. The table keeps at least 5 rows, and each box keeps at least 3 data rows.

Press `a` to show or hide the `ai` panel. edc reads the Claude and Codex data only after you turn on the panel. While `Enter` or `h` is open, that panel uses the panel area.

Set `defaults.top.panels` to start with the same list every time. If you do not set a list, the dashboard keeps its usual layout: the network view shows the `net` panel, and the events use the free space.

Set `defaults.top.process_sort` to `cpu`, `mem`, or `io` to choose the first order of the process list. `o` still changes the order.

Use `--columns` to choose the column groups of the all view. The list takes `net`, `cpu`, `mem`, `disk`, and `psi`, comma-separated, in the order that you want. `all` shows the five groups. Each group always shows its first columns, and the dashboard adds more columns while the width allows. If you remove a group, the other groups get its width. Add `+` after a name to add the columns of that group before the columns of other groups. For example, `--columns net+,cpu,mem` shows packets and network errors before `hot core`. Set `defaults.top.columns` to start with the same list every time.

Add `ai` to the list to show the Claude and Codex requests in a `claude` group and a `codex` group. Each row counts the requests that arrived after the previous row, up to its own time. Thus you can compare them with the other columns of the same row. In each group, `req` is the requests, and `tok` is the new input and output tokens together, the same value as `total` in `edc ai`. The columns do not include the tokens that the tool read from the prompt cache. `·` means 0. Claude Code writes a response to its log when the response ends, and edc reads the logs every 2 seconds, so the newest rows get their values 2 to 3 seconds later. `all` does not include `ai`. edc reads the Claude and Codex logs only when the list includes `ai`.

Add `temp` to the list to show a `temp` group. `all` does not include `temp`. On macOS, the dashboard with the usual layout adds the `cpu` and `gpu` columns at the end if the width that the other columns leave is sufficient, for example in a pane of 140 columns or more. From about 144 columns, it also adds the `max` column. These columns do not take the place of other columns.

- On Linux, the group has one `max` column, for example `48°C`. It is the highest thermal zone temperature. edc cannot tell if that zone is the CPU, so the title is `max`.
- On macOS, the group has a `cpu` column, a `max` column, and a `gpu` column. `cpu` and `gpu` are the averages of SMC temperature keys. `cpu` uses the P-core and E-core keys, and `gpu` uses the GPU keys. `max` is the highest value of all P-core and E-core keys (`Tp*` and `Te*`). Mac Performance Monitor shows the same value as its CPU temperature.
- If the table is too narrow, edc removes the `max` column first. The `cpu` value then gets the color of the `max` value: yellow from 90°C and red from 100°C.
- The cpu panel header shows `cpu 63°C max 86°C`, and shows `gpu` after the GPU use. If the header is too long for the panel, it shows only `cpu 63°C`, with the same color rule.
- On macOS, edc reads the SMC only when the dashboard shows the columns, or when the list includes `temp`. A sample then takes about 10ms more on an M4 Max, which has 73 keys. This needs no `sudo`.
- Apple does not document the SMC keys. edc uses the keys of the M4 row in the key table of Stats (exelban/stats). edc was checked on an M4 Max only. If a Mac has none of these keys, for example an older chip, an Intel Mac, or a virtual machine, `cpu` and `gpu` show `—`.
- On an M4 Max, the P-core keys that edc uses are 6.5 to 8°C higher than other P-core keys of the same core.
- On an M4 Max, the P-core keys change their content about every second. Sometimes they hold the temperatures, sometimes every key reads 40.0, and sometimes the keys hold small values such as -4 and 2.5. edc uses the P-core values only when all keys are in the temperature range and are not all the same. Otherwise, edc uses the last P-core values for 15 seconds, then shows `—`. Thus the `cpu` column can be some seconds late, and it shows `—` for the first seconds.

```toml
[defaults.top]
split = "net,disk"
view = "split"
panels = "net,ai,events"
process_sort = "io"
columns = "net+,cpu,mem"
```

`--view`, `--panels`, and `--columns` work only in the dashboard, as `--split` does. If you use `--view` with `--process`, the command exits with code 2. The config values do not stop runs that print the table.

Run `edc top setup` to choose these values with a live preview. The upper part lists the view, the column groups, the boxes, the panels, the process order, and the interval. The lower part shows the dashboard with real samples, and changes when you change a value.

- Use `↑` and `↓` to choose a row, and `←` and `→` to change a value or to choose a box or a panel.
- Press `Space` to turn a column group, a box, or a panel on or off. Press `[` and `]` to move it. On the columns row, press `+` to show more columns of a group first.
- Press `Tab` to show the preview at the full terminal size. The layout is the same as `edc top` after you save. Only the first status line shows the setup keys.
- Press `z` to show the preview at 80×24, then 120×30. edc skips sizes that do not fit the terminal. If a panel hides at the preview size, the panel row shows `+net hidden at 80×24`.
- Press `Enter` to see the `[defaults.top]` section, then `y` to save it.

`edc top setup` changes only the keys that you change. Other keys and sections keep their values. edc writes the whole file again and does not keep comments in the file. If the file changes while the setup is open, edc does not save and exits with code 2. If you quit with changes that you did not save, the command exits with code 4.

On macOS and Linux, the disk view shows IOPS and average `await` across physical disks.

On Linux, the disk view shows aggregate `busy%`, and the memory view shows memory pressure. Aggregate `busy%` can exceed 100 across multiple disks.

On Linux, some views also show optional columns. The CPU view shows `steal%` and `blocked`. `steal%` is the CPU time that the hypervisor gave to other guests. `blocked` is the number of tasks that wait for I/O now. The disk view shows `queue`, the average number of I/O requests in progress, added across physical disks. The network view shows TCP retransmitted segments (`retr/s`), sent resets (`rst/s`), and failed connection attempts (`fail/s`) per second. Optional columns appear only if all other columns fit and `signal` keeps at least 13 columns.

On macOS, the dashboard omits unsupported iowait, PSI, disk busy, file descriptor, listen overflow, softnet drop, conntrack, and I/O latency columns. The help page lists these limits. The memory and pressure views show `mem lvl`, the memory pressure level of the kernel (`kern.memorystatus_vm_pressure_level`): `normal`, `warn`, or `critical`. The CPU and pressure views show `blocked`, the number of processes in the `U` state. Linux counts tasks, so the two values are not the same unit.

On macOS and Linux, the network view shows interface errors and drops. On macOS, `edc` reads kernel interface statistics (`net.link.generic.ifdata`).

The memory view shows `swap/s`, the bytes per second that the kernel moves out to swap.

Press `s` for pressure. On macOS, it shows `mem lvl`, `blocked`, `load`, and `mem%`. On Linux, it shows CPU, memory, and I/O `some avg10`: the percentage of the last ten seconds during which at least some tasks waited for that resource. The `mem full` and `io full` columns show memory and I/O `full avg10`. This is the percentage of the last ten seconds during which all non-idle tasks waited at the same time. The Linux pressure view also shows `blocked`, the tasks that wait for I/O now, next to `io psi`. The CPU view shows the hottest core and an ASCII bar; on machines with more than 24 cores, the bar shows the first 24.

The detail view also lists the top three processes by CPU. The list refreshes in the background at most once a second, so it does not lengthen the observation interval. Without `--write`, only the dashboard collects it; the table and unfiltered `--json` output skip it. On Linux, `edc` compares the CPU ticks in `/proc/<pid>/stat` with the previous refresh, so the value covers the time since that refresh. On macOS, it uses the recent decaying average that `ps` reports.

The process panel shows `PID`, `COMMAND`, `STATE`, `CPU%`, and `MEM`. If the panel has room, it also shows `RSS` after `MEM`. `STATE` shows `run`, `sleep`, `iowait`, `zombie`, `stop`, `trace`, `idle`, `dead`, or `park`. `iowait` is the Linux `D` state: the process waits for I/O, and a signal cannot wake it. An `iowait` process waits for the disk. It does not prove that the process uses the disk.

If the terminal has 60 or more columns, the panel adds `READ` and `WRITE`. The disk view and `--process` always add them. Other views add them only when a value is available. These values are the bytes per second that reach the storage device, from `/proc/<pid>/io`. The panel shows `—` if `edc` cannot read the value. To read the processes of other users, run `edc top` as root.

`MEM` is the memory that the process holds. On macOS, it is the physical footprint, which includes compressed memory. On Linux, it is RSS plus swap (`VmSwap`). RSS does not count compressed or swapped pages, so a process with a memory leak can have a small RSS. If `edc` cannot read `MEM`, the panel shows RSS in a dim color. On macOS, `edc` cannot read this value for processes of other users, such as root or `_windowserver`. If you run `edc` with `sudo`, it reads them.

If the lowest `MEM` of each minute rises for 15 minutes, the `signal` column names the process, for example `node +360.0M/12m`. `edc` compares the lowest value of the first three minutes with the lowest value of the last three minutes, and the time is the gap between those two minutes. The rise must be 256 MiB or more, and at least half of the minutes must rise. A GC sawtooth or a single step does not count. In the memory view, the process that grows the most comes first, and the cell of each growing process takes the warning color. A dim RSS value stays dim. The warning becomes a danger if this rate fills the free memory in less than one hour. The first verdict needs about 15 minutes of samples. A pause or an `--interval` longer than one minute leaves a gap, and `edc` does not judge growth across a gap.

The panel ranks candidates by CPU in most views, by `MEM` in the memory view, and by I/O in the disk view. Press `o` to choose the rank without a change of the host columns. The title then shows the rank with `(o)`, for example `MEM rank (o)`. The I/O rank reads the I/O of every process from the next sample, so a process with low CPU and high I/O appears. The other ranks read the I/O of the candidates only. Before the list limit, the panel keeps five leaders by CPU, by `MEM`, and by `iowait` state. The I/O rank also keeps five leaders by I/O. The panel shows three candidates. If the terminal has 40 or more rows, the panel shows five.

The panel also shows up to two process groups above the candidates. A group is two or more processes with the same executable name, for example `gm (200 procs, 150 iowait)`. The groups use the rank of the panel: CPU, `MEM`, or I/O. A group must reach the minimum total of that rank: 10% CPU, 100 MB `MEM`, or 1 MB/s I/O. In the I/O rank, a group with `iowait` processes also appears. The memory total can count a shared page one time for each process, so `≤` marks it as an upper bound. A group line has no PID, and you cannot select it.

On Linux, the kernel adds the I/O of a child process to its parent when the parent reaps the child. A parent that starts many short-lived children can show the I/O of those children. Check the children before you blame the parent.

The panels and the key hints stay at the bottom of the screen. If the two hint lines fit in one line, the dashboard joins them. If the terminal has 145 or more columns, the process panel moves to the right. The detail and peaks panels and the key hints use the left side. The events use the left side when no other panel uses it. From 89 to 144 columns, the events stay to the right of the process panel. With `--process`, the panels stay below each other because the process lines are longer.

Press `Tab` to select a candidate. Use arrows to choose a process. Press `Enter` to focus its PID.

Process selection keeps the selected time while new samples arrive. Press `End` to return to live history.

The `signal` column puts host warnings before process CPU candidates. A candidate does not prove the cause of a host warning.

Process CPU uses 100% per core. Host CPU uses all cores as its total.

The process panel and `PROCESS` bar show the selected time. If a host sample fails, the dashboard shows the last success time.

The interval moves between 200ms, 500ms, 1s, 2s, 5s, 10s, 30s, and 1m. Resuming first creates a new baseline, and later rows show rates.

The dashboard quits to the previous screen and leaves no rows behind. Use `--write <DB>` to record while keeping the dashboard, or `--json` for JSON Lines.

`edc top` prints the earlier table instead of the dashboard in these cases:

- The command uses `--count` or `--json`.
- stdin or stdout is not a terminal.
- `NO_COLOR` is set.

On macOS, `edc` reads the CPU ticks of each core from the kernel with the Mach `host_processor_info` call. On Linux, `edc` reads `/proc/stat`. On both systems, every column follows the interval.

On Linux, the `n` view adds conntrack occupancy (`ct%`), listen overflows/s (`listen/s`), and softnet drops/s (`soft/s`). Its panel shows the selected sample's conntrack entries, TCP socket counts, and rates for listen drops, SYN cookies, conntrack drops, UDP receive-buffer errors, and softnet budget exhaustion. It also shows TCP memory pages against the `tcp_mem` ceiling, orphan sockets, and the rates of TCP memory pressure entries, aborts for memory, and pruned receive queues, plus the device-side drops that `/proc/net/dev` does not show: `rx_missed_errors` for a full receive ring and `rx_fifo_errors` and `tx_fifo_errors` for FIFO overruns, summed over the interfaces of the namespace except loopback. Use `↑`/`↓` for history, `Enter` for the five busiest interfaces and the settings at that sample, and `h` for peaks in the last 60 seconds. Conntrack occupancy warns at 90% and marks risk at 98%; neither proves a connection failure.

Collection uses the current network namespace, but softnet counters and TCP TIME_WAIT can be host-wide. TCP `CurrEstab` includes ESTABLISHED and CLOSE_WAIT. Socket counts are not local port utilization. Missing baselines, failed reads, or counter resets show `—` for rates. Conntrack statistics require an exposed `/proc/net/stat/nf_conntrack`; missing statistics do not prevent other collection.

JSON samples add `network_limits` with the namespace, `settings`, `gauges`, cumulative `counters`, and per-second `rates`. The counters and rates include `tcp_retrans_segs`, `tcp_out_rsts`, `tcp_attempt_fails`, `tcp_memory_pressures`, `tcp_abort_on_memory`, `tcp_rcv_pruned`, `nic_rx_missed`, `nic_rx_fifo`, and `nic_tx_fifo`. The gauges include `tcp_orphans` and `tcp_memory_pages`, and the settings include `net.ipv4.tcp_mem`. Readings include `status` and, where needed, `reason`; unobserved numbers are omitted. Save JSON Lines to analyze trends after the command exits.

## Top events

`edc top` keeps a warning from the `signal` column as an event when the warning stays on for 5 seconds. A warning that stops and starts again within 5 seconds stays in the same event. The dashboard keeps the last 100 events. Events stay in memory, and they disappear when the dashboard quits.

Each event keeps its worst value and the leading group and process at that sample. The candidates come from the view of the warning: I/O for disk and pressure warnings, `MEM` for memory warnings, and CPU for other warnings. Network warnings get no candidate. A growth warning names the growing process. A candidate does not prove the cause.

One fault often starts several warnings at the same time. A full disk raises `await`, `blocked`, `load`, `i/o`, and `psi io` together. Events that start within 5 seconds of the first one share one line. The line shows the worst warning and the number of the other warnings, for example `await 2034ms +4`.

| mark | meaning |
|---|---|
| `●` | The event is still on. |
| `≤` before the time | The warning was already on at the first sample. It can have started earlier. |
| `!` after the time of a history row | An event started at this row. |

The footer shows the recent events. If the footer has no room, one line above the panels shows the worst event that is still on.

Press `e` to open the event list. Each entry shows the worst warning, the other warnings with their worst values, and the candidates. Press `Enter` to go to the start of the entry. The history keeps 500 rows, so an older event keeps only its summary. Press `[` or `]` to go to the start of the previous or next entry.

## Top JSON output

Use `--json` to write one JSON object for each sample. Use `-` for stdout. A path gets a new file with mode 0600.

```bash
edc top --count 5 --json -
```

Each line has `time`, `hostname`, `cores`, the network and disk rates in bytes per second, the CPU values in percent, `load1`, `memory_pct`, and `swap_out_bytes_per_s`. macOS and Linux emit network errors and drops, and disk IOPS and await values. Linux additionally emits disk busy values, PSI `some avg10`, and memory and I/O PSI `full avg10`; `*_health_supported`, `disk_busy_supported`, and `psi_supported` tell consumers whether those values are supported. `memory_pressure_supported` tells whether the host reported a memory pressure level, and macOS then adds `memory_pressure` (`normal`, `warn`, or `critical`). macOS adds `thermal` (`nominal`, `moderate`, `heavy`, `trapping`, or `sleeping`). Linux adds `cpu_throttle_pct`, the time share of CPU package thermal throttling, and `temp_c`, the highest thermal zone temperature. On macOS, `cpu_temp_c` is the average CPU temperature, `cpu_temp_max_c` is the highest CPU core temperature, and `gpu_temp_c` is the average GPU temperature, but only if `defaults.top.columns` includes `temp`. The history database keeps only `temp_c`, so it keeps no macOS temperature. `gpu_busy_pct` is the busiest GPU. macOS reads it from IOAccelerator, and Linux reads it from the amdgpu `gpu_busy_percent` file. A value that the host does not report is omitted. The CPU panel shows the same values, and `thermal` from `heavy` up is a warning. The `--json` option removes the table and the header.

## Serve top to other hosts

Use `edc top serve` to publish the samples of one host over HTTP. Use `edc top --group` to read many hosts at once.

Create a token file with mode 0600. The token needs at least 16 bytes and no whitespace.

```bash
umask 077; head -c 32 /dev/urandom | base64 > ~/.config/edc/top-serve.token
chmod 600 ~/.config/edc/top-serve.token
edc top serve
```

The default token file is `top-serve.token` next to the config. The default listen address is `:9797`. The sample `name` is the host name. Use `--name` to change it. Use `--listen` and `--interval` to change the address and the sampling interval.

By default, the token and the data are not encrypted. For TLS, give `--tls-cert` and `--tls-key` together. All hosts can share one certificate. On the client, give the CA file of that certificate with `--ca`.

Every request needs the header `Authorization: Bearer <token>`. The API is read-only and accepts GET only.

| Endpoint | Reply |
|---|---|
| `/v1/sample` | One JSON sample, the same fields as `--json`, plus `schema_version`, `name`, and `disk_space` |
| `/v1/stream` | Server-sent events, one `sample` event for each interval |
| `/v1/history` | The recorded samples of a period, only with `-w` |

`/v1/sample` and `/v1/stream` accept `top=N` (0 to 100) for the process list and `sort=cpu|mem`. Other parameters give 400. Status codes: 401 for a wrong token, 405 for a method other than GET, 404 for another path, 503 before the first sample.

```bash
curl -H "Authorization: Bearer $(cat ~/.config/edc/top-serve.token)" 'http://web-1:9797/v1/sample?top=5&sort=mem'
```

Use `edc top --group <group>` to read every host of an inventory group. `--inventory` selects the inventory file as in `check --group`. `--token-file` selects the token file, and the default is the same as for serve. `--port` selects the serve port. `--ca` switches the connection to https. Each host name comes from the `target` of the inventory, or from the name.

```bash
edc top --group web
edc top --group web --count 1 --json -
```

In a terminal, the group opens a list. Press `s` to sort, `/` to filter, and `q` to quit. Press `c` to change the column set: `overview`, `cpu`, `mem`, `disk`, `net`, and `psi`. A host that cannot measure a value shows `-`. For example, macOS has no PSI. In `overview`, a wide terminal adds more columns in the order of the `edc top` all view: disk IOPS and await, packets, network errors and drops, disk busy, PSI, and swap out. A column that no shown host measures is not added. The view colors a value with the thresholds of `edc top` (see [Top thresholds](#top-thresholds)). Yellow is a warning and red is a danger. The view does not color a host that is not `ok`, because its values are old. Use Up and Down to select a host, and press Enter to open its detail. The detail shows every value of each set and the 10 processes with the most CPU. Press Esc to go back to the list. An older serve also sends the process list. With `--count` or `--json`, edc prints one row for each host in each round. The exit code is 0 if all hosts are `ok` in the last round, and 1 if not. The DETAIL column tells the reason.

The `DISK FREE` column shows the free space and the free percent of one local filesystem, as `72.5GB/8%`. edc selects the filesystem with the least free percent. The `MOUNT` column shows its mount. In the interactive list, `MOUNT` is in the `disk` set and in the detail. The free space is the space that a user other than root can write, as the `Avail` column of `df`. Serve reads the free space one time each minute with `statfs`, not one time for each sample. Each sample sends the last value in `disk_space`. Serve does not read network filesystems, FUSE, tmpfs, or overlay. A network filesystem can make `statfs` wait for the server without an end. Serve also does not read read-only mounts, because they cannot become full. If `statfs` does not answer in 2 seconds, serve skips that mount until the call ends. The DETAIL column then names the mount. If the last value is older than 3 minutes, serve does not send it, and the column shows `-`. An older serve does not send the value either. The column uses the thresholds of disk use: yellow at 90% used, and red at 95% used.

A trend draws one bar for each minute. The bar is the average of the samples in that minute. A trend column draws the last 12 minutes: `CPU TREND` in a wide `overview`, and a trend of the main value in `cpu`, `mem`, `disk`, and `net`. CPU and memory use a fixed scale of 0 to 100, and load uses the core count, so a small change stays small. Disk and network use the highest average in the graph. A minute without samples is a blank. The trend column takes the color of the average of its last minute, so a short spike does not color it. The detail draws the trend of CPU, memory, load, disk, and network for up to 60 minutes, with the average and the maximum of that time.

If serve records samples (`-w`), the view reads the last 60 minutes from `/v1/history` when it opens. Otherwise the trend starts when the view opens. The detail title tells which source the trend uses.

| State | Meaning |
|---|---|
| `ok` | The host answered with a sample. |
| `unreachable` | The connection failed or the host did not answer in time. |
| `unauthorized` | The token is wrong. |
| `not_ready` | The host has no sample yet. |
| `schema_mismatch` | The host uses another `schema_version`. |
| `invalid` | The body is not a valid sample. |

To read the recorded samples of a period, add `--since`, `--from`, or `--to` to `--group`. Each host must run serve with `-w`.

```bash
edc top --group web --since 6h
edc top --group web --since 7d --step 6h
edc top --group web --from 2026-12-08T00:00:00Z --to 2026-12-08T06:00:00Z --json -
```

`--since` reads the last period up to now. `--from` and `--to` take RFC3339 times. Without `--from`, the period starts 1 hour before `--to`. Without `--to`, the period ends now. You cannot use `--since` with `--from` or `--to`. You cannot use `--count`, `--interval`, `--interactive`, `--top`, or `--sort` with a period.

The table shows one row for each host. `SAMPLES` is the number of samples. The other columns show the average and the maximum for the period. `DISK` adds read and write, and `NET` adds in and out. The average is the mean of the samples. It does not use the window of each sample.

With `--json`, edc writes one line for each sample as it reads the samples: `{"host", "state": "ok", "sample"}`. The sample has the fields of `/v1/history`. If a host fails, edc writes one more line for that host with `state` and `detail`. A host that is `ok` and has no samples in the period gets no line.

To read one row for each period of a fixed length, add `--step`. The serve on each host computes the rows. Thus, edc reads less data than with the samples.

```bash
edc top --group web --since 24h --step 1h
```

The periods start at multiples of `--step` from 1970-01-01 00:00 UTC. If the step does not divide one day, such as `7m`, the periods do not start at midnight. The first period and the last period can be shorter, because `--from` and `--to` cut them. Thus, these periods can have fewer samples. `--step` must be 1s or more. The table shows one row for each host and period, in time order. The `START` column shows the start of the period in local time. A host that fails or has no periods gets one more row with its state and detail. With `--json`, edc writes one line for each period: `{"host", "state": "ok", "bucket"}`. The bucket has `start`, `count`, and `avg` and `max` for `cpu_pct`, `memory_pct`, `load1`, `disk_bytes_per_s`, and `net_bytes_per_s`. With `--step`, `--limit` counts periods.

edc stops reading a host after 10000 samples. Use `--limit` to change this number. The samples of one time stay together, thus a host can give some more samples than the limit. If a host has more samples, its state is `truncated`, and its last JSON line has `next`. Each host has its own `next`. In the table, the average and the maximum of that host then cover only the samples before `next`. To see the whole period, use `--step`. To read the remaining samples of a host, run the command again with `--from` set to the `next` of that host.

The exit code is 0 if each host is `ok` or `truncated`, and 1 if not. If you stop the command before all hosts end, the exit code is 1. A period adds these states:

| State | Meaning |
|---|---|
| `no_history` | The host answered 404 for `/v1/history`. Serve runs without `-w`, or the edc on the host is older. |
| `truncated` | edc stopped at `--limit` samples or periods. |
| `unsupported` | The host answered 400 for `--step`. The edc on the host is older. |

`serve` records to SQLite only with `-w`. This record is smaller than the record of `edc top -w`.

| Option | Default | Effect |
|---|---|---|
| `--record-interval` | `10s` | edc writes one sample for each interval. The host values are the average of that interval. The process values are from the last sampling interval. |
| `--record-top` | `20` | edc writes the top processes by CPU and the top processes by memory. `0` writes no process. |
| `--retain` | `7d` | edc starts a new run each day and deletes the runs of `serve` that are older. It does not delete the runs of `edc top -w`. |

These options need `-w`. `--record-interval` cannot be shorter than `--interval`. An `edc history` view that follows one process shows that process only for the samples where it is in the top list.

Use `/v1/history` to read the samples that `serve -w` recorded. Without `-w`, the path gives 404.

| Parameter | Default | Value |
|---|---|---|
| `from` | `to` minus 1 hour | RFC 3339 time, included |
| `to` | now | RFC 3339 time, not included |
| `limit` | `360` | 1 to 2000 samples, or periods with `step` |
| `step` | none | Go duration of 1s or more, such as `5m` |

The reply has `schema_version`, `name`, `from`, `to`, and `samples`. Each sample has the host fields of `/v1/sample` and `window_s`, the seconds that the sample covers. The samples have no process list. They come only from the runs of `serve`, in time order. If more samples are in the period, `next` is the time to give as `from` in the next request. A page does not split the samples of one time, so a page can hold more than `limit` samples only when one time holds more. With `step`, `samples` is empty. The reply then has `step_s`, the step in seconds, and `buckets`, one entry for each period that has samples. The entries have the fields of the `bucket` line of `--json`. If more periods are in the period, `next` is the start of the next period. A page reads at most 100000 samples. After this number, the page ends at the start of the next period, also with fewer than `limit` periods. Other parameters, a bad time, a `step` below 1s, or `from` not before `to` give 400.

```bash
curl -H "Authorization: Bearer $(cat ~/.config/edc/top-serve.token)" 'http://web-1:9797/v1/history?from=2026-12-08T00:00:00Z&limit=2000'
```

### Show this machine without serve

Add `--local` to show this machine in one more row. `edc` measures this machine inside its own process, so this machine needs no serve. The row is named `local` and comes after the hosts of the group. Without `--group`, the output has only this row, and `edc` reads no inventory and no token file.

```bash
edc top --group lab --local
edc top --local --count 1 --json -
```

To add the row each time for one group, set `local: true` in `group_options` of the inventory. Then `edc top --group lab` adds the row without `--local`. Other commands do not read this key, and `edc setup remote` keeps it.

```yaml
group_options:
  lab:
    local: true
```

An edc older than this key cannot read an inventory that has it.

The first row waits for one sample, about one interval. With `--since`, `--from`, or `--to`, the `local` row reads the serve records on this machine: first the `top.db` of `edc top serve install`, then the default DB of `edc top serve -w`. If neither file exists, the row is `no_history`. If this machine also runs serve and is in the group, the machine shows in two rows. `edc` does not merge them.

### Run serve as a service

Use `edc top serve install` to start serve as a service and keep it running. On Linux, it starts at boot. On macOS, it starts when the user logs in. It takes the options of `edc top serve`.

| OS | Service | File | Records | Log |
|---|---|---|---|---|
| Linux | systemd unit, run as root | `/etc/systemd/system/edc-top-serve.service` | `/var/lib/edc/top.db` | `journalctl -u edc-top-serve.service` |
| macOS | LaunchAgent of the user | `~/Library/LaunchAgents/org.x-mesh.edc.top-serve.plist` | `~/Library/Application Support/edc/top.db` | `~/Library/Logs/edc/top-serve.log` |

```bash
sudo edc top serve install -n        # show the unit and the steps, change nothing
sudo edc top serve install --name web-1
edc top serve uninstall              # macOS: run as the user, not with sudo
```

- install shows the service file and asks before the change. `--yes` does not ask. `-n` changes nothing.
- install always records. Give `-w <path>` to use another database. The unit holds absolute paths, because the service does not know the shell directory or `HOME`.
- If the token file is not there, install writes a new random token with mode 0600 and does not show the value. An existing token file stays.
- `edc top --group` reads all hosts with one token file. If you read hosts together, put the same token on each host before install, or use `edc top serve install --group`.
- `--listen` must name a fixed port. install refuses port 0.
- install waits until the service runs and the port is open. If serve stops, install exits 1 and names the log.
- If you run install again, it writes the new file and restarts the service.
- `edc update` restarts the service when the service runs the file that it replaced. See [Update](configuration.md#update).
- On Linux, serve does not restart after exit status 2, the status of an option or token error. On macOS, launchd starts it again after 10 seconds.
- On macOS, the agent runs while the user is logged in. Over SSH with no login session, install stops before it writes a file.
- uninstall stops the service and removes the file. The token file and the records stay.

### Install serve on a group

Use `edc top serve install --group <group>` on your machine to install serve on each host of an inventory group. It uses the inventory and the OpenSSH setup of `edc remote`. Each host must have edc 0.109.0 or newer.

```bash
edc top serve install --group lab -n             # show the plan, change nothing
edc top serve install --group lab                # ask, then install
edc top serve install --group lab --host web-3   # only this host
```

For each host, edc does these steps:

1. It finds `edc` in the `PATH` of the remote shell, then in `~/.local/bin` and `/usr/local/bin`. It reads the version and the config directory of that edc. The service runs this absolute path.
2. It reads `/v1/sample` with your token. If serve answers `ok`, edc skips the host.
3. It creates the config directory with mode 0700 if it is not there. Then it copies your token file to a temporary name in that directory with mode 0600.
4. It moves the token to `top-serve.token` and runs `edc top serve install --yes` on the host. The remote edc selects systemd or launchd. If install fails, edc puts the previous token file back.
5. It reads `/v1/sample` again and shows one row for each host.

- The plan shows the edc path, the edc version, the serve state, and the action of each host. edc changes nothing before you answer. `--yes` does not ask.
- `--token-file` names the token file on your machine. The default is the same file that `edc top --group` reads.
- edc skips a host whose serve answers with your token. If you give `--host` or a serve option, edc installs on the selected hosts again.
- If serve answers `unauthorized`, it uses another token. edc replaces that token.
- If serve answers `invalid` or `schema_mismatch`, it can run with TLS or another edc. edc does not replace it, and the action is `blocked`. Select the host with `--host` to install again. The new service file then replaces the old one.
- If the remote install succeeds but your machine cannot read `/v1/sample`, the result row says so. Check the address in the inventory, `--listen`, and the firewall. Each run installs on such a host again.
- `--listen`, `--interval`, `--record-interval`, `--record-top`, and `--retain` go to the remote install. `--name` needs exactly one host.
- `--tls-cert`, `--tls-key`, and `-w <path>` name files on the remote host, so `--group` refuses them.
- On Linux, the SSH user must be root. On macOS, the user must be logged in.
- If a host has no edc, an older edc, or no SSH connection, its action is `blocked` and the command exits 1.

## Filter processes in top

`--process <filter>` narrows the process list to the processes you name. The filter is a comma-separated list.

A number must equal a PID. Other terms match part of the command name without case sensitivity.

A process that matches any term stays in the list.

With `--process`, the detail panel that `Enter` opens also shows the recent RSS change of each matching process. [Recent RSS changes in top](observe-process-deltas.md) describes how edc compares the observations.

On Linux, the command name is `comm`, which the kernel cuts at 15 characters. On macOS, it is the executable path.

```bash
# dashboard: opens the process view, and Enter shows the busiest matches
edc top --process output-mesh
# JSON lines: add a processes array to each sample
edc top --process 4321,worker --json /tmp/edc-host.jsonl
```

With `--process`, the dashboard shows a highlighted `PROCESS` bar under the title. It names the filter and the current values of the matched processes. When the terminal is narrow, the bar drops the last values first. The dashboard also opens the process view. Each row shows the matched processes at one sample. It shows the number of matches, their CPU%, memory (`mem`), threads, open files, and disk read and write per second. One core is 100 CPU%. With `--ebpf`, the row also shows the average run-queue wait and the average block I/O latency in milliseconds. A value that `edc` cannot read shows `—`. Press `1` for the host columns and `f` to return to the process view. `Enter` shows the busiest matches for the selected row.

Select a row and press `f`. If the first signal is a host value, `f` opens its view.

Press `f` again to select a process candidate. Use arrows to choose a process. Press `Enter` to focus its PID.

Press `/` to edit the filter. Press `Esc` to close process selection, then press `Esc` again to clear the filter.

Rows from a different filter show `—` for process values. They do not represent the current filter.

The filter runs before the list is cut to the busiest processes. A quiet process that matches stays in the list.

The detail view starts with totals over every match: count, CPU, memory, threads, open file descriptors, and disk I/O. Next, it lists the three busiest matches and `+N` for the rest. The remaining lines show process resource limits. The `signal` column then reflects only the matches.

With `--json`, a sample adds two fields. `processes` holds up to 50 matches, busiest first. `process_total` is the sum over every match: `count`, `cpu_pct`, `rss_bytes`, `memory_bytes`, and `threads`. CPU is 100% per core. `processes` is `[]` when nothing matches. Each process has these fields:

| Field | Meaning |
|---|---|
| `pid`, `started` | `started` is the start time in UTC. A PID can be reused, so `(pid, started)` names one process. |
| `ppid`, `cwd` | parent process ID and working directory. Without root, the `cwd` of another user's process is absent. |
| `command`, `cpu_pct`, `rss_bytes` | name, CPU since the last refresh, resident memory |
| `memory_bytes` | the memory that the process holds: physical footprint on macOS, RSS plus `VmSwap` on Linux. In `process_total`, it is absent if one match has no value. |
| `threads` | thread count (Linux and macOS) |
| `fds` | open file descriptors (Linux) |
| `disk_read_bytes_per_s`, `disk_write_bytes_per_s` | disk I/O bytes per second from `/proc/<pid>/io` on Linux and libproc on macOS |

A field that `edc` cannot read is absent. It is not set to zero.

On Linux, `fds` and disk fields need the same user or root. A filter reads details for at most 50 processes.

On macOS, libproc supplies thread counts and disk I/O counters. File descriptor counts remain unavailable. Process CPU retains the recent `ps` average.

Disk rates require two samples of the same process. The dashboard shows the baseline state or the libproc error.

`no ev` means that the eBPF observer is active but collected no events in that interval. It does not mean zero latency.

Without `--process`, JSON output has no process fields.

`--process` needs the dashboard, `--json`, or `--write`. The table has no process column, so `edc top --process x --count 5` stops with exit code `2`.

### Process resource limits (Linux)

With `--process`, the process panel shows FD usage and the soft limit for the selected candidate.

Press `Enter` on a history row to see resource details for the retained processes.

The cgroup v2 details show group memory usage, the local memory limit, local OOM counts, and CPU throttle counts.

Each shared cgroup appears once in the detail view. These values describe the group, not one process.

Memory usage includes descendant groups. The local memory limit does not include ancestor limits.

Local OOM counts are cumulative for the lifetime of the cgroup. They do not include descendant events.

CPU throttle counts cover the interval between two samples. They describe the group's own CPU limit, not ancestor limits.

The first CPU sample establishes a baseline. A counter reset or an interrupted observation requires a new baseline.

JSON adds `limits.fd` and `limits.cgroup` to each process. Each metric includes a `status` and an optional `reason`.

Unavailable values remain absent. Unlimited FD and memory limits use explicit boolean fields.

The command distinguishes unsupported metrics, denied access, unavailable namespace paths, and read errors. cgroup v1 and macOS resource limits are unsupported.

These metrics use the [Linux cgroup v2 interfaces](https://docs.kernel.org/admin-guide/cgroup-v2.html).

### CPU wait and I/O latency with `-d`

`-d` or `--detail` adds what `/proc` cannot give: how long the matched processes wait for a CPU and how long their block I/O takes. It needs `--process`. On Linux, it also needs root or `CAP_BPF` and `CAP_PERFMON`, and kernel BTF. Without them, `edc top` stops with exit code `3` and says whether the host is unsupported or a capability is missing. It is tested on Linux 5.15 and 6.17. Linux 5.15 does not give `prev_state` to the `sched_switch` tracepoint, so on that kernel `edc` reads the task state instead.

`--ebpf` is the same option. It stays for scripts that use the earlier name. In the dashboard, `-d` also works without `--process`. The values then start when you choose a process with `f` or `/`. The `PROCESS` bar and the process view then show the run-queue wait and the I/O latency.

```bash
sudo edc top --process output-mesh -d
sudo edc top --process output-mesh -d --json /tmp/edc-host.jsonl
```

The dashboard adds a third line to the detail view: `ebpf 1s · runq 7584 avg 5.80ms p95 <16.384ms · io 704 avg 0.07ms p95 <0.256ms`. On Linux, the line ends with the three system calls with the longest waits, for example `· wait futex 1.20s epoll_wait 800.00ms read 12.00ms`. With `--json`, each process and `process_total` get an `ebpf` object:

| Field | Meaning |
|---|---|
| `window_s` | seconds the counts cover, since the previous sample |
| `io_supported`, `p95_supported` | whether the source can count block I/O and keep a distribution. Both are `true` for `ebpf` and `false` for `libproc`. |
| `runq_count`, `runq_avg_ms`, `runq_p95_ms` | On Linux, times a thread of the process became runnable and then got a CPU, and the wait in between. On macOS, the context switches in the window and the average wait per switch, with no p95. A high wait with a low `cpu_pct` means the CPU is oversubscribed. |
| `io_ops`, `io_bytes`, `io_avg_ms`, `io_p95_ms` | block I/O requests the process issued, their bytes, and the time from issue to completion |
| `waits` | Linux only: up to five system calls with the longest waits in the window. A wait starts when a thread of the process sleeps and leaves the CPU, and it ends when the thread runs again. Each entry has `syscall`, `count`, and `total_ms`. `-` is a wait outside a system call, for example in a page fault. |
| `context_switches`, `unreadable` | macOS only: the context switches in the window, which `runq_count` repeats, and the matches that macOS refused to read |

`p95` is the upper edge of the power-of-two bucket that holds the 95th percentile, so the real value is below it. A latency is left out when there were no events. `process_total` merges every match, and its p95 comes from the merged distribution. `edc` watches the 4096 busiest matches.

- A block I/O request belongs to the task that issues it. Synchronous reads, direct I/O, and `fsync` land on the process. Buffered writes are issued later by a kernel flusher, so they land on `kworker`. Use `disk_write_bytes_per_s` for those bytes.
- `edc` translates the kernel's PIDs into the PID namespace it runs in, so the filter matches inside a container as well.
- The first sample after a process appears has no `ebpf` object, because the counts start when `edc` begins to watch it.
- `source` in the `ebpf` object names how the values were counted: `ebpf` on Linux, `libproc` on macOS.
- A wait counts in the sample in which it ends. A thread that sleeps for the whole window does not add to that window. A wait includes the run-queue wait after the wakeup, so do not add `waits` to `runq_avg_ms`. After `edc` starts to watch a process, it counts the waits of a thread only after the thread wakes once.

macOS has no public hook for scheduler or block I/O events. On macOS, `-d` therefore counts only the CPU wait, without root, from libproc's cumulative counters. The wait is the runnable time minus the CPU time, and `runq_count` is the number of context switches in the window, so `runq_avg_ms` is the average wait per switch. There is no distribution, so `runq_p95_ms` is left out, and I/O cannot be counted, so the `io_*` fields are absent. The dashboard shows `n/a` in those cells. Without root, macOS refuses to read the processes of other users. `edc` counts them in `unreadable`, leaves out the `runq_*` fields when it read none of the matches, and shows `root` in the dashboard. The x86_64 build stops `-d` under Rosetta, because the translated clock may not match the kernel counters; use the arm64 build.

```bash
edc top --process Safari -d
```

On macOS, a process in the `U` state (uninterruptible wait) shows as `iowait` like Linux `D` and joins the blocked candidates.

## AI tool usage

`edc ai` shows the tokens that Claude Code and Codex use on this host. It also shows the account limits of both tools and their reset times.

```bash
edc ai                      # dashboard (press q to quit)
edc ai --count 3            # three samples as a table
edc ai --count 1 --json -   # one JSON line
```

In a terminal, `edc ai` opens a dashboard. Each row of the table is one interval: 10s, 1m, 5m, or 1h. To change the interval, press `+` or `-`. The `▸` row is still open. To move through 24 hours of history, use `↑`, `↓`, PgUp, PgDn, and End. The `Σ` rows sum the last 10 minutes, the last hour, and the last 24 hours. If the terminal is 131 columns or wider, the right side shows the sessions of `edc ai sessions`. If the terminal is narrower, the title shows the number of sessions that need you. See [AI sessions](#ai-sessions).

edc counts the tokens from the local logs. Every 2 seconds, it reads only the new lines.

- Claude Code: `~/.claude/projects/**/*.jsonl`. edc counts each message once.
- Codex: the growth of the cumulative token count in `~/.codex/sessions`.

The table counts this host only. The tokens that other machines or claude.ai use show only in the limit percentages.

`in` is new input, and `cache` is input that the tool read from the prompt cache. `total` is `in + out`. It does not include `cache`, because the cache reads grow with the length of a conversation and hide the work that the tool did. `hit` is `cache / (in + cache)`, rounded down. For Claude, `in` includes the tokens that Claude Code wrote to the cache, so these tokens count as misses. If an interval has no input, `hit` shows `-`. The `--json` output has `cache_hit_percent` with one decimal place, and it omits the field for an interval without input. The table needs 88 columns.

The limit boxes show each window with its use, its reset time, and the time left.

- Codex: edc starts `codex app-server` and asks it. The `codex` command must be in `PATH`.
- Claude on Linux: edc calls `https://api.anthropic.com/api/oauth/usage`, the API behind `/usage` in Claude Code. It sends the token in `~/.claude/.credentials.json`. edc does not print, store, or refresh this token.
- Claude on macOS: edc reads the usage that the Claude Code status line gives to `edc ai statusline`. See the end of this section.

Anthropic does not document the Claude usage API, and the API answers frequent calls with HTTP 429. So edc calls it at most every 5 minutes. After a 429, edc waits 10 minutes, then 20 minutes, then at most 30 minutes. Until the next call, the box shows the saved values and their age.

`--poll` sets the time between limit calls. The default is 60s, and the minimum is 30s. On Linux, Claude keeps its own interval of 5 minutes or more.

Without a terminal, or with `--count` or `--json`, edc prints samples in place of the dashboard. `--count N` stops after N samples, and 0 runs until you stop edc. `--json <path|->` writes one JSON object for each sample. A file gets mode 0600.

edc writes each reset that it detects to `ai-resets.jsonl`. It keeps the last Claude values in `ai-claude.json`. Both files are in the directory of the history database. For that directory, see [Top recordings and history](history.md#top-recordings-and-history).

On macOS, Claude Code keeps the token in the Keychain. edc does not read the Keychain. Claude Code gives the 5-hour and 7-day limits to its status line command. `edc ai statusline` saves these limits to `ai-claude-statusline.json` in the same directory.

To connect the status line, install edc in its permanent location first. Then run this command:

```sh
edc ai statusline install
```

The command changes only `statusLine.command` in `~/.claude/settings.json`. It keeps the old command, so `cship` becomes `edc ai statusline -- cship`. The old file stays in `settings.json.edc-backup`. To restore the old command, run `edc ai statusline uninstall`.

The values come from the last Claude Code request. The box shows their age. The text output adds an `updated` line when the values are 1 minute old or more. The macOS box does not show the plan name. The status line input does not include it.

## AI sessions

`edc ai sessions` shows each Claude Code and Codex session on this host. It shows the sessions that need you first.

```sh
edc ai hooks install            # add the edc hook to Claude Code and Codex
edc ai sessions                 # live screen in a terminal (press q to quit)
edc ai sessions --count 1       # one snapshot
edc ai sessions --needs         # only the sessions that need you or failed
edc ai sessions --json -        # JSON for a script or a status line
```

In a terminal, `edc ai sessions` stays open. It reads the new events every 2 seconds. Use `↑` and `↓` to select a session. The lines under the list show its directory, terminal, process ID, and full detail. Press `n` to show only the sessions that need you. Press `a` to show the ended sessions. If you add `--bell`, edc rings the terminal bell when a session starts to need you. Outside a terminal, or with `--json`, edc prints one snapshot. `--count N` prints N snapshots, one every 2 seconds. Under each Claude Code session, indented rows show the subagents, background shells, and monitors that run now in that session. They use the same rules as `edc ai agents`. With `--json`, they are in `tasks`. You can select these rows too. To open the activity of the selected session or row, press Enter. To go back, press `Esc`. The right side of `edc ai` shows the same rows.

The data comes from hooks. `edc ai hooks install` adds `edc ai hook claude` to `~/.claude/settings.json` and `edc ai hook codex` to `~/.codex/hooks.json`. The command keeps the other hooks. The old files stay in `settings.json.edc-hooks-backup` and `hooks.json.edc-hooks-backup`. To remove only the edc entries, run `edc ai hooks uninstall`.

Install edc in its permanent location before you install the hooks. The settings keep the full path of the edc executable.

Each hook appends one line to `ai-events.jsonl` next to the history DB. The line keeps the event, the session ID, the directory, and a short detail of 160 characters or less. The detail can be the start of a prompt, the end of a response, or the command of a permission request. The hook does not keep the full prompt, the full response, or the tool input. If the file grows past 8 MiB, the hook moves it to `ai-events.jsonl.1`. The hook always exits with status 0, so an error does not stop the agent.

| State | Cause |
| --- | --- |
| `! needs you · approval` | The agent asks for permission to use a tool. The detail shows the tool and the command. |
| `! needs you · question` | The last response ends with a question, or Claude Code shows a choice (`AskUserQuestion`). The detail shows the question. |
| `! needs you · input` | An MCP server asks for input. |
| `× failed · error` | The turn stopped because of an API error. |
| `▸ working` | The agent works on a prompt. The detail shows the current tool and its run time, or the last response text. |
| `▸ working · bg` | The main conversation waits, but a subagent or a background shell of the session still runs. The detail shows the last response. The rows under the session show the running work. |
| `· waiting` | The turn ended, or the agent waits for a prompt. |

The last column shows the context of the last request and its percentage of the context window. In `edc ai sessions`, a bar of 5 cells comes before it. At 80% or more, the column is yellow. At 90% or more, the column is red, because the tool will compact the context soon. Codex records the context window. Claude Code does not record it, so edc uses 1M when the context is more than 200K. For a smaller Claude context, edc shows only the size. The right side of `edc ai` shows only the percentage.

The token column shows the input and output tokens of the session. It does not include the tokens that the tool read from the prompt cache, as `total` in `edc ai`. For Codex, edc reads the total from the last `token_count` event. For Claude Code, edc reads the full transcript once and then only the new lines. If `↑` follows the tokens, the session used more tokens per minute in the last 5 minutes than 1.5 times its average. If a tool call failed in the current turn, `✗` and the count of failures come before the detail of a working session. The selected session also shows these lines: `model` (the model, the effort, the branch, the permission mode, and the sandbox), `context`, `turn` (the turn time, the tool calls, and the failures), `tokens` (the totals, the last request, and the tokens per minute), and `error` (the start of the last failed tool result). If the start of the turn is not in the last 256 KiB, the tool count starts with `≥`.

For a working session, edc reads the last 256 KiB of the transcript. It finds the last tool call, response text, or thinking step. If edc finds none, the detail shows the start of the prompt. The selected session also shows the prompt in the `task` line.

After you approve a request, no hook event comes until the turn ends. Thus edc shows `working` when the transcript changes after the request. When the agent process stops without a `SessionEnd` event, edc shows the session as ended. edc knows the process only from the `SessionStart` event. A session that started before the install shows `-` in the terminal column. edc hides it after 12 hours without events.

Codex runs hooks only when `config.toml` sets `hooks = true` in `[features]`. Codex also asks you to trust each new hook. edc does not install a Codex permission hook, so a Codex session shows `needs you` only for a question.

## AI agents

`edc ai agents` shows the Claude Code work that runs now on this host. Each running session comes first, then the subagents and background shells that it started. A background shell is a Bash command that Claude Code runs with `run_in_background`.

```sh
edc ai agents                   # live screen in a terminal (press q to quit)
edc ai agents --count 1         # one snapshot
edc ai agents a5f19b            # the activity of one session, agent, or shell
edc ai agents bjfk162ua -f      # follow the output of a shell until it ends
edc ai agents a5f19b --json -   # one JSON object for each activity line
```

edc reads the transcripts in `~/.claude/projects/`. If you set `CLAUDE_CONFIG_DIR`, edc reads that directory. You do not need a hook. The list shows only running work. A finished agent or shell leaves the list.

| Row | Running when |
| --- | --- |
| `● session` | The main conversation is in a turn. If it waits for an `AskUserQuestion` answer, it is not running. The row also shows as `idle` when only its agents or shells run. |
| `◆ agent` | The last response called a tool, or a background shell that the agent started still runs. A `killed` notification stops it. |
| `$ shell` | The transcript recorded the start, and the output does not end with `[exited with code N]` or `[killed]`. The completion notification also ends it. |
| `◷ monitor` | Claude Code started a `Monitor` watch, and no end notification or `[Monitor expired …]` event came. The watch also ends when its `timeout_ms` passes. The row shows the time left and the last event. |

A `TaskStop` result ends the shell or monitor that it names at once. edc does not guess from the time of the last write, because a shell can run for many minutes without output. If you installed `edc ai hooks`, edc also removes the work of a session whose process stopped. Without the hooks, the work of a session that Claude Code did not close normally can stay in the list for 24 hours.

The ID argument can be a part of an agent, shell, or monitor ID, a session ID, or the path of a `tasks/<id>.output` file of Claude Code. This also finds finished work. If the argument matches more than one item, edc shows the first 10 matches and exits with status 2.

Each activity line starts with the time. `▶` is a prompt, `·` is a response, `✗` is a failed tool call, `│` is a line of shell output, and `■` shows that the item stopped. A tool line shows the tool and its target. For Bash, the description comes before the command. edc keeps 160 characters or less of each line. A `✗` line shows the start of the failed result. edc does not show thinking, the full tool input, or the output of a successful tool call. For a session, edc starts at the last 256 KiB of the transcript. For a shell, edc starts at the last 64 KiB of the output and removes escape sequences. With `-f`, edc follows new lines. A shell stops at its end line. A session or an agent can start again, so edc follows it until you press Ctrl-C.

In the live screen, use `↑` and `↓` to select a row. To open its activity, press Enter. The activity screen stays open after the item finishes. To read older lines, press `↑`, `PgUp`, or `Home`. To follow again, press `End`. To go back to the list, press `Esc`.

## AI session history

`edc ai history` reads the records of ended Claude Code and Codex sessions. It answers three questions with evidence: why the agent did not run calls in parallel, where it waited, and whether the same failure repeated. It reads `~/.claude/projects` and `~/.codex/sessions` on this host. If you set `CLAUDE_CONFIG_DIR`, edc reads that directory. edc sends nothing out and does not change the records.

```sh
edc ai history --since 7d                    # list the sessions of the last 7 days
edc ai history 603d6895                      # one session with its activity and findings
edc ai history 603d6895 --check parallel     # the evidence of one check
edc ai history 603d6895 --turn 611           # one turn with its tool calls
edc ai history --project astar --check failures --json -
```

The list shows the sessions that changed within `--since` (default `7d`). Use `--project NAME` and `--tool claude|codex` to filter it. The columns are `session` (the first 8 characters of the ID), `tool`, `project`, `last`, `turns`, `tools`, `par`, `wait`, `compact`, and `size`.

- `par` is the share of tool steps that ran 2 or more calls at once.
- `wait` is the time that the steps waited on tools and agents.
- `compact` is the number of context compactions.

A turn starts with a prompt that you typed. Task notifications, command wrappers, and compaction summaries do not start a turn. A step is one assistant response with its tool calls. In a Claude Code record, the lines with the same `message.id` form one step. In a Codex record, calls with no output between them form one step. A tool step is a step with 1 or more calls.

edc hides two kinds of sessions unless you add `--all`. An automated session comes from `claude -p` or the Claude Agent SDK (entrypoint `sdk-cli`), or from `codex exec`. A probe session has fewer than 2 typed prompts and fewer than 5 tool calls. The header line counts the hidden sessions. edc never lists the records of subagents as sessions, because the parent session covers them.

Give a session prefix of 6 or more characters to open one session. The view has three parts. SESSION shows the ID, the tool, the project, the time span, the file, and the size. ACTIVITY shows the lanes `user`, `tools`, `par`, `wait`, and `compact` over at most 60 time slots. FINDINGS shows one line for each check, marked `✓` (ok), `!` (warn), or `✗` (fail). If a prefix matches more than one record, edc prints up to 10 candidates and exits with status 2.

`--check parallel|waits|failures|events|all` prints the evidence of one check, or of all four. Each evidence item points to a line in the session record. `--turn N` prints the prompt of turn N and each step with its calls.

| Check | Warn | Fail |
| --- | --- | --- |
| `parallel` | 20 or more counted tool steps, and fewer than 20% of them ran 2 or more calls | none |
| `waits` | One call took 5 minutes or more | none |
| `failures` | Any call failed | The same error text came 3 or more times |
| `events` | A call was denied | none |

The `failures` check trims each error, keeps the first line, and replaces each run of digits with `#` before it counts. The `waits` check sums the time that each step waited. Calls with no result add no wait. The `parallel` check also counts the parallel steps that came within 3 turns after a prompt that asks for them, such as "parallel" or "병렬". The record cannot show why the agent chose one way, and the text says so. The `events` check counts background calls, denied calls, and compactions.

REPL scripts are not judged. Claude Code can run many tool calls inside one `REPL` call, and the record does not show whether they overlapped. The `parallel` check leaves steps that hold only REPL calls out of the share. If REPL steps are more than half of the tool steps, the check reports ok with the text "not judged". Do not read this text as a good result.

A Codex record has no approval or denial event. For Codex, the `events` check says that denials are not in the record, and `denied_calls` is not in the summary.

If a session is still writing or ended in the middle of a line, edc cannot read the last line. A named session then exits with status 2 and gives the byte offset and the `--partial` command. With `--partial`, edc drops the cut line and sets `status` to `partial`. The list always drops the cut line and marks the row `partial`. A file that edc cannot read becomes a row with an error, and the other rows stay.

To read sessions on other hosts, add `--group NAME`. `--inventory FILE` selects the inventory file. Without it, edc searches for the inventory as `edc find --group` does. `--inventory` needs `--group`. edc runs `edc ai history` with the same arguments on each host over SSH and reads its JSON. Each host has a state.

| State | Meaning |
| --- | --- |
| `ok` | The host returned a report. |
| `absent` | The host has no session with this ID. |
| `unsupported` | The edc on the host is too old and has no `ai history`. |
| `missing` | The host has no edc. |
| `unreachable` | SSH failed. |
| `timeout` | The host did not answer in 60 seconds. |
| `truncated` | The output was more than 8 MiB. edc does not read it. |
| `failed` | Any other failure. `detail` has the first line of stderr. |

If any host is not `ok` or `absent`, `status` is `partial`. The text output prints one block for each host.

`--json <path|->` writes JSON. With a path, edc creates the file with mode 0600. Do not parse the text output. Its wording can change.

| Output | Fields |
| --- | --- |
| List | `schema_version`, `status`, `tool`, `since`, `sessions`, `hidden`, `summary` |
| One session | `schema_version`, `status`, `tool`, `session`, `summary`, `findings` |
| With `--check` | The session fields, and `steps` with `line`, `turn`, `step`, `calls`, `tools`, `wait_ms` for every tool step |
| With `--turn` | The session fields, and `turn` with its steps and calls |
| With `--group` | `schema_version`, `status`, `tool`, `group`, `inventory`, `hosts` |

`status` is `ok`, `partial`, or `error`. An error has `error` with `code`, `text`, `cause`, and `next`. `summary` holds `turns`, `steps`, `tool_steps`, `tool_calls`, `parallel_steps`, `parallel_share`, `repl_calls`, `repl_inner_calls`, `wait_ms`, `compactions`, `failed_calls`, `denied_calls`, and `background_calls`. Each finding has `kind`, `level` (`ok`, `warn`, or `fail`), `text`, `evidence` (`file`, `line`, `turn`, `step`), and `next`, a list of follow-up commands. The `text` of a finding is English.

| Exit code | Meaning |
| --- | --- |
| 0 | No finding has the level `fail`. |
| 1 | The report is written and one finding has the level `fail`. This is a state of the session, not an edc error. |
| 2 | A usage error, an unknown session, an ambiguous prefix, or a record that edc cannot read. With `--group`, no host returned a report. |

A list exits with 0 or 2 only. `edc agents install` adds these commands to the instruction files of your agents. See [AI agent instructions](configuration.md#agents).

## Read logs

`edc view <file>` reads a log with color. In a terminal, it opens a screen at the end of the file. The screen follows new lines as the file grows. You do not need `-f`.

```bash
# screen: the last 10,000 lines, then each new line
edc view /var/log/nginx/access.log
# keep more lines on the screen and in the stats
edc view -n 50000 app.log
# read another command's output
kubectl logs -f deploy/api | edc view
# pipe: the bytes stay unchanged, and -f follows like tail -F
edc view -f app.log | grep timeout
```

`edc view` reads five formats. It selects the format from the first lines.

| Format | Example | Color |
| --- | --- | --- |
| access | nginx and Apache common and combined logs, also with the request without quotes and a request body | status class, time in gray, the JSON-RPC method in cyan |
| json | one JSON object on each line | level, time in gray; other keys as `key=value` |
| level | `2026-10-26 10:00:00 ERROR message` | level word, time in gray |
| syslog | `2026-10-27T06:12:36+00:00 host sshd[1]: message` or `Oct  7 06:12:36 host sshd[1]: message` | program in cyan, time and host in gray, one word of the message |
| goloop | `D\|20260713-02:58:06.638211\|c248\|1\|CS\|syncer.go:210 message` | level letter, module in cyan, time and location in gray |

An nginx in front of a JSON-RPC node often writes the request without quotes and adds the request body and the request time: `127.0.0.1 127.0.0.1  [28/Aug/2026:10:54:19 +0900] POST /api/v3 HTTP/1.1 400 106  "curl/7.81.0"  {"method":"icx_sendTransaction"} HTTP/1.1 0.005`. `edc view` reads this as the access format. The `method` of a JSON body is cyan and joins the path in the top paths, for example `/api/v3 icx_sendTransaction`, because the path alone does not say what the request did. The detail shows `body`, `rpc method`, and `request time`.

The level must be an uppercase word such as `ERROR` or `WARN`, or a `level=` value. A lowercase "error" in the message is not a level. In the level format, a line without a level belongs to the line above it. This keeps a stack trace with its error. A Spring Boot line such as `2026-11-12 13:51:11.258 ERROR --- [main] c.e.Job : failed` is a level line, and the logger fills the top programs.

The syslog format reads `auth.log`, `syslog`, and the output of `journalctl`. The line has no level, so `edc` reads the level from a word of the message. `error`, `fail`, `failed`, `failure`, `invalid`, `refused`, `denied`, `fatal`, `panic`, and `segfault` make an error. `warning`, `warn`, `timeout`, `timed out`, and `deprecated` make a warning. `accepted` and `success` turn green and set no level. An uppercase level word in the message wins. This is the one format where a lowercase word sets the level. The address after `from`, as sshd writes it, fills the top clients, and the panel lists the top programs.

The goloop format is the log of an ICON goloop node: the level letter (`P`, `F`, `E`, `W`, `I`, `D`, or `T`), the time, the wallet, the chain id, and the module, with `|` between them, then the source location and the message. The module fills the top programs. A line that does not start with a level letter, such as a stack trace after a panic, belongs to the line above it.

Press Up or PgUp to stop the list. The header then shows `paused` and counts the new lines. Press End, `l`, or Esc to follow again. Press `n` to go to the next error line and `N` to go to the previous one. An error line has the level `error` or `fatal`, or a 5xx status. If the list follows the new lines, both keys go to the newest error. With a filter, they look only at the lines that the filter keeps. In an access log, the list shows the time, status, method, bytes, and path. A host, client, or date that is the same on every kept line is hidden, and the header names it, for example `hidden: host int.example.com · client 203.0.113.9`. Press `c` to show the raw lines. Press Left or Right to scroll the list sideways.

Press `/` to type a filter. Press Enter to show the fields of a line, the whole line, and the stack trace lines below it.

The stats panel shows the lines per second, the errors, the status classes or the levels, the last error, and the top exceptions, paths, clients, and programs. It counts only the lines that the screen keeps, 10,000 by default. To count a whole file, use `--stats`, or keep more lines, for example `edc view -n 500000 boot.log`.

`edc view --stats boot.log` prints the stats of the whole input without the screen. It reads the input once and does not keep the lines, so a large file also works. It prints the lines, the events, the time of the first and the last event, the errors, the status classes or the levels, the last error, and the top 10 exceptions, paths, clients, and programs. It decompresses a `.gz` or `.zst` file. Each top list keeps at most 65,536 different values. If a field has more, for example paths with a request ID, edc keeps the more frequent half and marks the list `approximate counts`. In that list, a count can be lower than the real count. `--stats` counts the whole input, so you cannot use it with `-n` or `-f`.

In a stack trace, the first line that names an exception gives the exception of its event, for example `java.lang.IllegalArgumentException: Invalid URI path`. The top exceptions count events by the class name without the package and the message. A word with a digit in the message becomes `N`, so `block 14124 not found` and `block 14125 not found` are one entry. A `Caused by:` line after the first exception is not counted again. `Exception in thread "main" ...` and Python and JavaScript exception lines also count. The detail of the event shows its `exception`. If the terminal has 120 columns or more, the panel is on the right. The panel is as wide as its longest row and at most 38 columns, so a log with few stats leaves more room for the lines. If the terminal is narrower, the panel is below the list. Press `i` to hide the panel.

When a filter is on, the panel counts only the lines that match it. The panel title shows `filtered`, and the `filter` row under it shows the whole filter. The header also shows the filter after the status. The `events` row shows the matched lines and all kept lines, for example `3 / 6`. Each status class or level shows its percent of the counted lines.

Press Tab to select a row in the panel. Use Up and Down to move. Press Enter to add the row to the filter, for example `path:/api/users` or `status:5xx`. If the filter has a term for the same field, the new term replaces it. You stay in the panel, so you can select a client next. Press Backspace to go back to the filter before the last change, as Esc does in the list. Press Esc or Tab to go back to the list.

In the list, Esc goes back one step. If a line is selected, Esc follows the new lines again. Then each Esc changes the filter back to the filter before it. For example, `score status:2xx` goes back to `score`, and then to all lines. Press `x` to clear the whole filter. The header shows `x clear` while a filter is on. Esc brings the cleared filter back.

A filter is a list of terms with spaces between them. A line must match all terms.

| Term | Lines that it selects |
| --- | --- |
| `timeout` | lines that contain the text, in uppercase or lowercase |
| `path:/api/users` | lines with this path. The value must match all of the field. |
| `path:/api/*` | lines with a path that starts with `/api/`. `*` matches any text. |
| `status:5xx`, `status:404` | lines with a status class or a status code |
| `client:`, `method:`, `rpc:`, `level:`, `program:` | lines with this client address, HTTP method, JSON-RPC method, level, or program |
| `exception:IllegalArgument*` | events with this exception, as the top exceptions show it, and their stack trace lines |
| `-path:/health`, `-healthz` | lines that do not match the term after `-` |

Put quotes around text with a space to find it as one phrase, for example `"connection refused"`. Without quotes, each word is a term. Put quotes around a field value with a space too, for example `path:"/api/v3 icx_sendTransaction"`. Put `\` before `*`, `"`, `\`, or a space to use it as a letter, for example `path:/api/a\*b`. A filter that the panel adds uses these escapes, so it selects only the value in the panel. An unknown field name is text, so `10:00:01` finds a time. If `edc` cannot read the filter, the input stays open and shows the problem.

If logrotate moves the file, `edc view` reads the rest of the old file. If it cannot read the rest, it says so. Then it marks the place and reads the new file from the start. If the file becomes smaller, or if the bytes it last read are no longer there because the file was rewritten in place, it reads the file from the start again.

If the output is not a terminal, or if `NO_COLOR` is set, `edc view` writes the bytes unchanged, like `cat`. `-n N` writes the last N lines. When the input is a pipe, it keeps at most 64 MB of one line; a longer line keeps its first part, and stderr says how many lines were cut. `-f` follows the file like `tail -F`. If you give `-f` without `-n`, it starts with the last 10 lines.

## Read files

`edc cat <path...>` prints files with their paths. It colors config files and source code.

```bash
# two files, each below its path line
edc cat .env.local .env.production
# a source file with line numbers, in the pager
edc cat -n -p internal/edc/cat.go
# the files directly in a directory
edc cat /etc/nginx/sites-enabled
# subdirectories and hidden files too
edc cat -r --hidden config/
# keys and structure only
edc cat --mask .env
# the output of a different command
kubectl get cm app -o yaml | edc cat --as yaml
```

Each file starts with a path line that holds `==>`, the path, the format, and the size. The content follows. An empty line separates two files.

The file name selects the format. edc reads these config formats itself and colors keys, strings, numbers, and comments:

- `dotenv`: `.env`, `.env.*`, and `*.env`
- `json`: `*.json`, `*.jsonl`, and `*.ndjson`
- `yaml`: `*.yaml` and `*.yml`
- `toml`: `*.toml`
- `ini`: `*.ini`, `*.cfg`, `*.cnf`, `*.conf`, `*.properties`, and the systemd units `*.service`, `*.socket`, `*.timer`, `*.mount`, and `*.target`

For other files, edc uses the [chroma](https://github.com/alecthomas/chroma) lexers. They know source code such as Go, Python, and shell scripts, and files such as `Dockerfile`, `Makefile`, and `nginx.conf`. edc colors keywords, strings, numbers, and comments. In a diff, it colors added and removed lines. Source code larger than 512 KB prints without color, and the path line says so.

`--as <format>` sets the format for all inputs. Give one of the config formats, a language name such as `go`, `python`, or `bash`, or `text` for no color. An unknown name is an error with status 2.

`edc cat` prints a file in an unknown format without token colors. For a binary file, it prints the path line and omits the content. In a terminal, it removes escape sequences from the content, so a file cannot move the cursor or change the terminal.

`-n` shows line numbers. The numbers start from 1 in each file.

If you give no path and stdin is a pipe, `edc cat` reads stdin. The path `-` also reads stdin. stdin has no file name, so give the format with `--as`.

For a directory, `edc cat` prints the files directly in it in name order. It also reads a file that a symbolic link points to. `--hidden` adds hidden files. `-r` reads subdirectories too. With `-r`, it applies `.gitignore` and does not follow symbolic links. It reads a directory that you name, even if a `.gitignore` rule excludes it. `--no-ignore` turns off the `.gitignore` rules.

`--mask` keeps the keys and the structure and replaces each value with `••••••••`. It hides all values, not only the values with a secret name. It also hides a comment that comes after a value on the same line. An `ini` file has three cases where it hides the whole line. The line has an indent, has no value, or continues a line that ends with `\`. Such a line can be a part of the value before it.

`--mask` reads only the five config formats. It cannot hide the values in source code, in a file in an unknown format, or in a binary file. edc skips that input, writes the reason to stderr, and exits with status 1.

By default, `edc cat` writes to the terminal directly, like `cat`. `-p` sends the output in a terminal to the command in `PAGER`. If `PAGER` is not set, it uses `less`. If `LESS` is not set, edc sets it to `FRX`. Then `less` exits at once when the output fits one screen, and the content stays on the screen. If `PAGER` is `cat` or empty, or if `TERM` is empty or `dumb`, `-p` uses no pager. `-p` also uses no pager when stdin comes from the keyboard. edc splits `PAGER` at spaces and does not run it through a shell. If the pager cannot start, edc writes to the terminal directly.

If the output is not a terminal, `edc cat` writes the bytes unchanged, like `cat`, without path lines and without a pager. With `-n`, it adds the numbers in the form of `cat -n`. With `--mask`, it writes the masked lines. If `NO_COLOR` is set in a terminal, it prints the path lines and the content without color.

If edc cannot read a file, it writes the cause to stderr, prints the other files, and exits with status 1.

## Identify a file

`edc file <path...>` tells you what a file is. It selects the type from the content, not from the name. It also shows the file status, the attributes, and details for the type. `edc file` only reads. It does not change, move, or delete a file.

```bash
# one file: type, first bytes, status, and type details
edc file /usr/bin/ssh
# the sha256, compared with checksums.txt in the same directory
edc file --hash edc_linux_amd64.tar.gz
# read a file larger than 256 MiB to the end
edc file --full /var/log/syslog
# several files, one line each
edc file /etc/hosts /etc/resolv.conf
# a directory: its entries, counted by type
edc file /etc/ssh
# JSON for a script
edc file /etc/hosts --json -
```

For one path, `edc file` prints a block. The block starts with the kind, the real path, each link of a symbolic link chain, and the type. Then it shows the first 64 bytes in hex, or 256 bytes with `-v`. If the file holds a PEM private key, the dump stops after the `BEGIN` line. If the file is a DER private key, a PKCS#12 bundle, or an encrypted PKCS#8 key, edc shows no bytes. `--redact` removes the dump.

A section follows for each inspector that applies to the file:

| Section | Files | What it shows |
| --- | --- | --- |
| File status | all | mode, owner, group, links, size, allocated size, times, mount point, filesystem |
| Attributes | all | xattr names, SELinux label, macOS quarantine, flags, ACL |
| Text | text | encoding, byte order mark, line endings, lines, final newline, longest line, and the syntax of JSON, YAML, and TOML |
| Log | text with timestamps | log format, first and last timestamp, time order |
| Executable | ELF and Mach-O | format, architecture, linkage, interpreter, needed libraries, Go version |
| Certificate | PEM, DER, and SSH public keys | subject, issuer, validity, SAN, keys |
| Archive | tar, zip, gzip, zstd, xz, and bzip2 | format, entries, uncompressed size, largest entries |
| SQLite | SQLite databases | page size, journal mode, text encoding, tables |
| Hash | with `--hash` | sha256, and the result of the comparison with `checksums.txt` |
| Open by | one path only | the processes that hold the file open |
| Package | one path only | the package that owns the file, and a comparison with the package record |

For 7z, rar, and lz4, the Archive section shows only the format. edc does not read their content.

With several paths, `edc file` prints one line for each path: the status, the kind and type, the size, the path, and the most important fact. The process and package lookups search the whole host, so edc does them only for one path. In JSON, the `next` field of each path gives the command for one path.

For a directory, `edc file` counts the entries directly in it by type. It reads the first bytes of each regular file. It does not go into subdirectories and does not follow symbolic links. It reads at most 10,000 entries. It counts the files where the name and the content do not agree, and the files that it cannot read. It does not hash the files in it, and it does not look up processes or packages.

### Limits

- To select the type, edc reads at most the first 4096 bytes of a file.
- Some values need the whole file: the line counts, the sha256, the package comparison, and the archive entries. edc reads them only for a file of 256 MiB or less. For a larger file, it lists the value under `not measured` and shows `edc file --full <path>` as the next command. `--full` reads the whole file.
- The syntax check reads only a file of 8 MiB or less. `--full` does not change this limit.
- In a compressed archive, edc stops after 4 GiB of decompressed data. The values are then lower bounds. `--full` does not change this limit.
- `--timeout` sets one time limit for all paths. The default is 10s. A path without an answer at the limit gets the status skip, and the paths after it do not start.

The JSON field `not_measured` lists each value that edc did not measure, as `<value>: <reason>`. For example, a text file of 286 MiB gives `text: size_limit`. These entries are possible:

- `text: size_limit` and `text: timeout`
- `syntax: size_limit`
- `sha256: size_limit` and `sha256: timeout`
- `package: size_limit`
- `archive: size_limit`, `archive: timeout`, and `archive: stream_limit`

### Warnings

A warning sets the status of the path to warn. These facts give a warning:

- The extension does not agree with the content, for example a `.gz` name on a text file.
- A symbolic link is broken, forms a loop, or has more than 40 links in a row.
- A JSON, YAML, or TOML file has a syntax error.
- A certificate expired, expires within 30 days, or is not valid yet. A PEM block does not parse.
- The sha256 is different from the entry in `checksums.txt`.
- The file is different from its dpkg or rpm record. Config files of dpkg and rpm do not give a warning.
- The macOS quarantine attribute is set.
- A process holds a deleted file of the same name, for example after a log rotation.
- A SQLite `-wal` file is not empty, so the table list can be old.
- An archive is truncated or cannot be read.
- edc cannot read some processes, or the time limit stops the scan of processes or of a directory.
- The file changes while edc reads it.

If edc cannot read a path, the path fails. A path that does not exist also fails. For one path on Linux or macOS, edc then looks for a process that holds a deleted file of that name. If it finds one, the path gets a warning. The exit status is 1 when a path fails, and 0 in other cases.

### Platform notes

- Package: on Linux, edc compares the file with the dpkg md5sums or with `rpm -V`. For a dpkg config file, edc uses the checksum in the `Conffiles` field of the dpkg status file. For a file under the Homebrew `Cellar`, edc names the formula and the version, but it does not compare the content. Homebrew keeps no checksum for each file.
- Processes: on Linux, edc reads `/proc`. On macOS, it runs `lsof`. To see the processes of other users, run edc as root. Without root, Linux gives a warning, and on macOS the Open by section says that `lsof` shows only your processes.
- On Linux, edc also finds a holder by the inode in `/proc/<pid>/fdinfo`. If the kernel has no inode line in fdinfo, edc can miss holders that opened the file through another name. The Open by section then says so.

## Search logs

`edc grep <pattern> [path...]` searches logs. It prints lines like `grep`: the path when you give several files, the line number with `-n`, and context lines with `-C N`. It searches a directory recursively. It skips binary files and reads `.gz` and `.zst` files in order.

```bash
# plain text in a directory
edc grep timeout /var/log/app/
# 5xx responses in the last 10 minutes
edc grep --since 10m --ordered --status 5xx /var/log/nginx/access.log
# the newest 20 errors, with their stack traces
edc grep --level error --last 20 app.log
# regular expression, any case, two lines of context
edc grep -E -i -C 2 'order=[0-9]+' app.log
# another command's output
kubectl logs deploy/api | edc grep -i refund
```

With `--level`, `--status`, `--since`, or `--until`, you can leave out the pattern when the first argument is an existing file or directory.

`edc grep` reads less than `grep` in three ways.

| Option | What it skips |
| --- | --- |
| `--since` with `--ordered` | `--since` and `--until` filter lines by their timestamps. Add `--ordered` when the log is in time order. Then `edc grep` checks the order at 16 points, skips a file whose last timestamp is before `--since` (a `.gz` or `.zst` file by its modification time), and bisects the timestamps to start near `--since`. A recent window of a multi-GB log reads a few MB. Without `--ordered` it reads the file whole, because a few probes cannot see a short backward run between them. |
| `--last N` | It reads the file from the end and stops after N matches. |
| index | On the second search of a file of 64 MB or more within 24 hours, it builds an index in the cache directory. Later searches read only the blocks that can hold the pattern, the time, the level, or the status. The time ranges in the index are exact, so this works without `--ordered`. |

The index records, for each 1 MB block, the letter trigrams, the time range, the levels, and the status classes. It takes 0.8% of the file. The first search of a file reads the file whole, like `grep`, and leaves a marker. `--index` builds the index now, and `--no-index` ignores it. `edc grep` discards the index if the file shrinks or if its first or last indexed block changes. If a block does not match its checksum, the search drops the index and reads the file whole. When more than 20% of the blocks could match, the file is read in order instead.

The index assumes a log that only grows. A file edited in place keeps its index until it shrinks or its first or last indexed block changes. Use `--no-index` or `--verify-index` for such a file. When stderr is a terminal, every search reports whether it used, built, or skipped the index. Use `--verify-index` to compare the index result with a whole read.

`--level warn` matches lines at warn or above. Lines of a stack trace carry the level and the time of their `ERROR` line. `--status` accepts `5xx`, `404`, and `500-503`, separated by commas. `--since` and `--until` accept `10m`, `2h`, `1d`, `2026-10-27 09:00`, and `09:00`.

Exit codes: 0 when a line matched, 1 when no line matched, 2 on an error.

## Find files

`edc find [pattern] [path...]` finds files and directories by name. To search the contents of files, use `edc grep`.

```bash
# open a picker in the current directory
edc find
# open the file that you pick
vim "$(edc find)"
# go to the directory that you pick
cd "$(edc find -t d)"
# write the best matches for a pattern
edc find nginxconf /etc
# files of 100 MB or more that changed in the last 10 minutes
edc find --changed 10m --size +100M /var
# pick from the lines of another command
git ls-files | edc find
```

| Command | Result |
| --- | --- |
| `edc find` in a terminal | A picker opens. Enter writes the path to stdout. |
| `vim "$(edc find)"` | The picker uses the terminal, and stdout gets only the path. |
| `edc find <pattern> [path...]` | The matches go to stdout, best first. |
| `edc find .`, `edc find /etc`, `edc find src/` | One argument that is `.` or `..`, or that contains `/` and names a directory, is the path, not the pattern. |
| `<command> \| edc find` | If you give no path, the lines of stdin are the candidates. `--type`, `--size`, and `--changed` need paths on disk, so they cause an error here. |
| No terminal and no pattern | All candidates go to stdout in path order. |

### Picker

Type to filter the list. The top line shows the number of matches and candidates. While `edc find` reads directories, the list grows. With an empty query, the files that changed last come first. Each row shows the path, the size of a file, and the time since the last change. A directory ends with `/`, and a symlink ends with `@`.

| Key | Action |
| --- | --- |
| `Enter` | Write the selected path to stdout and exit. |
| `Esc`, `ctrl+c` | Exit without output, with exit code 130. |
| `↑` `↓`, `ctrl+p` `ctrl+n`, `PgUp` `PgDn`, `Home` `End` | Move the selection. |
| `Backspace`, `ctrl+w`, `ctrl+u` | Delete a letter, a word, or the query. |
| `←` `→` | Change the scope: name, text, or meaning. The query stays. |
| `ctrl+o` | Open the selection in `$VISUAL` or `$EDITOR`. If both are empty, `vi` opens it. |
| `ctrl+v` | Open the selected file in `edc view`. |
| `ctrl+f` | Type a pattern, and read the `edc grep` result for the selection in `edc view`. |
| `ctrl+t` | Open `$SHELL` in the selected directory, or in the directory of the selected file. `EDC_PATH` holds the absolute path of the selection. Without `SHELL`, edc opens the login shell in `/etc/passwd`, or `/bin/sh`. The picker closes and edc becomes the shell, so `exit` goes back to the shell that ran `edc find`. |
| `Tab` | Show or hide the preview of the selection. |

The preview shows the mode, the size, and the age of the selection. For a regular file, it shows the lines in the first 64 KiB. A file with a NUL byte shows as binary. For a directory, it shows the first 200 names, and for a symlink, its target. The preview does not open a FIFO, a socket, or a device file, because a read can block or change the device. If the terminal is 120 columns or wider, the preview is on the right. Otherwise it is below the list.

The scope line below the query shows the three scopes. The name scope filters the paths that `edc find` read. The text scope searches the file contents for the query, with the engine of `edc grep --code`. A query in lower case ignores case. The meaning scope ranks code by meaning, with the engine of `edc search --meaning`. The picker does not download the semantic model: without the model, the meaning scope ranks by keywords and the status line says so. The text and meaning scopes search after you stop typing, and they need two letters or more. A row shows the path, the line number, and the line. The preview shows the lines around the match. With the ignore rules off (`ctrl+r`), the text scope also searches hidden files. `edc find` writes only the path in every scope. A pipe on stdin has no files to search, so the picker shows only the name scope.

When the editor or `edc view` exits, the picker comes back. If stdout is not a terminal, `ctrl+o`, `ctrl+v`, `ctrl+f`, and `ctrl+t` do nothing, because the output goes to the command that called `edc find`.

### Matches

The letters of the pattern must appear in the path in the same order, so `adjrn` finds `audit_journal.go`. If you separate words with spaces, all words must match. A match in the file name, at the start of a word, or in consecutive letters gets a higher score. A skipped `_`, `-`, `.`, or `/` does not break consecutive letters, so `sshdconfig` finds `sshd_config` first. If two scores are equal, the shorter path comes first. If the pattern has no capital letter, case does not matter.

To match a full file name, put `=` before the word. `=nginx.conf` finds `/etc/nginx/nginx.conf`, but not `nginx.conf.bak` or `conf.d/nginx.conf.default`. You can mix this word with fuzzy words: `etc =nginx.conf`. The case rule stays the same. If you use `--group`, the edc on each remote host must know this syntax. An older edc reads `=` as a normal letter and does not compare the full name. Run `edc update` on that host.

`-E` makes the pattern a regular expression over the path. Then the matches go out in path order.

### What edc find reads

- Hidden files are included. `.git` is skipped.
- `.gitignore` applies only if the search starts inside a git work tree. If the search starts in `/srv`, the `.gitignore` of a deployed checkout does not apply, so ignored logs stay in the result. `--no-ignore` turns off the rules.
- The search stays on the file system of the path and does not go into other mounts. `--cross-mounts` goes into them. Kernel file systems such as `/proc`, `/sys`, and `/dev` are always skipped.
- Container image layers under `/var/lib/docker/overlay2`, `/var/lib/docker/image`, `/var/lib/containerd/io.containerd.snapshotter.v1.*`, and `/var/lib/containers/storage/overlay*` are skipped, because each image holds a copy of `/etc` and `/usr`. `--layers` includes them. Container logs under `/var/lib/docker/containers` stay in the result.
- Symlinks are not followed.
- If a directory does not answer for 5 seconds and no other work is left, `edc find` names the directory on stderr and stops with the result that it has. `--timeout` (default 60s) limits the whole search.
- When stderr is a terminal, a summary line names the skipped mounts, kernel file systems, and layers. `-v` lists each path.

`--type` takes `f`, `d`, or `l`. `--size +100M` keeps regular files of 100 MiB or more, and `--size -1K` keeps files under 1 KiB. `--changed 10m` keeps the entries that changed in the last 10 minutes. `edc find` reads the size and the time of each entry only for `--size`, `--changed`, and the picker. `-0` ends each path with NUL for `xargs -0`. `--json <path>` writes the matches, the skipped directories, and the unread directories.

### Find on more hosts

`edc find --group <group> <pattern> <path...>` runs `edc find` on each host of an `edc remote` group. It uses the same inventory and OpenSSH settings as `edc remote`. You must give a path, because `.` on a remote host is the home directory of the SSH user.

```bash
edc find --group web nginx.conf /etc
```

stdout gets one `host:path` line for each match, so you can pipe it. stderr names each host that `edc find` could not search, and the reason. If the remote `edc` is older than `edc find`, the host shows `edc is too old`. Then run `edc update` on that host. `edc find` does not use `find(1)` on a host without `edc`, because its matches and defaults are different. `--json <path>` writes the result of each host.

### Speed

These values come from Ubuntu 25.10 with 12 CPUs and a warm cache (2026-11-12).

| Search | `edc find` | `find` |
| --- | --- | --- |
| `/usr`, 254,334 entries | 0.21–0.24 s with 4 workers, 0.12 s with 12 workers | 0.47–0.50 s (`-name`) |
| `/`, one file system, with `--layers` | 1.26–1.31 s, 807,298 entries | 1.76–2.0 s (`-xdev`), 807,834 entries |
| `/`, one file system, default | 0.60–0.62 s, 387,419 entries | — |

With `--layers`, `find` lists 536 entries more: the 535 entries under `.git`, which `edc find` skips, and the start path `/`. With the default, the list was equal to the list of `find / -xdev` without the image layers and `.git`. A query over 800,000 paths takes 11–16 ms. `edc find` uses 4 workers by default to keep the CPU load low on a production host. `--workers` changes the number.

Exit codes: 0 when a path matched or you picked one, 1 when no path matched, 2 on an error, 130 when you cancelled the picker.
