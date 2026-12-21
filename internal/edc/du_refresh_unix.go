//go:build linux || darwin

package edc

import (
	"context"
	"errors"
	"os"
	"slices"
	"sort"
	"time"

	"golang.org/x/sys/unix"
)

const duMtimeSlack = 2 * time.Second

// duPoll은 트리의 디렉터리 mtime과 남긴 큰 파일의 크기를 다시 본다. since보다 늦게 바뀐 디렉터리는 바로 아래 항목만 다시
// 읽는다. 디렉터리 mtime은 항목이 생기거나 지워질 때만 바뀌므로, 제자리에서 커지는 파일은 큰 파일 줄로 남긴 것만 잡힌다.
func duPoll(ctx context.Context, walker *duWalker, root *duNode, since time.Time, floor uint64, forced map[*duNode]bool) duRefreshResult {
	result := duRefreshResult{started: time.Now()}
	type item struct {
		node  *duNode
		path  string
		depth int
	}
	var changed []item
	var files []duFileChange
	stack := []item{{root, root.name, 0}}
	for len(stack) > 0 {
		if ctx.Err() != nil {
			result.err = ctx.Err()
			return result
		}
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		var stat unix.Stat_t
		err := unix.Lstat(current.path, &stat)
		if !current.node.dir {
			switch {
			case err != nil || stat.Mode&unix.S_IFMT == unix.S_IFDIR:
				files = append(files, duFileChange{node: current.node, gone: true})
			case uint64(stat.Blocks)*512 != current.node.bytes:
				files = append(files, duFileChange{node: current.node, bytes: uint64(stat.Blocks) * 512})
			}
			continue
		}
		// 지워진 디렉터리는 부모의 mtime이 바뀌어 부모를 다시 읽을 때 빠진다. 탐색한 디렉터리 자신은 부모가 없어서 여기서 뺀다.
		if current.node == root && (err == nil && stat.Mode&unix.S_IFMT != unix.S_IFDIR || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR)) {
			result.dirs = append(result.dirs, duDirRescan{node: root, gone: true})
			result.duration = time.Since(result.started)
			return result
		}
		if err != nil || stat.Mode&unix.S_IFMT != unix.S_IFDIR {
			continue
		}
		// FAT과 HFS+는 mtime을 1~2초 단위로 적는다. 기준보다 조금 앞선 변경도 다시 읽어야 놓치지 않는다.
		if forced[current.node] || duStatMtime(&stat).After(since.Add(-duMtimeSlack)) {
			changed = append(changed, current)
		}
		for _, child := range current.node.children {
			stack = append(stack, item{child, duJoin(current.path, child.name), current.depth + 1})
		}
	}
	rescanned := map[*duNode]bool{}
	sort.SliceStable(changed, func(i, j int) bool { return changed[i].depth < changed[j].depth })
	for _, dir := range changed {
		rescan, ok := duRescan(ctx, walker, dir.node, dir.path, false, floor)
		if ctx.Err() != nil {
			result.err = ctx.Err()
			return result
		}
		if ok {
			result.dirs = append(result.dirs, rescan)
			rescanned[dir.node] = true
		}
	}
	// 다시 읽은 디렉터리의 큰 파일은 다시 읽기가 크기를 정한다.
	for _, file := range files {
		if !rescanned[file.node.parent] {
			result.files = append(result.files, file)
		}
	}
	result.usage, result.usageOK = duStatfs(root.name)
	result.duration = time.Since(result.started)
	return result
}

// duRescan은 디렉터리 하나를 다시 읽는다. full이 아니면 이름이 같은 하위 디렉터리는 내려가지 않고, 새로 생긴 하위
// 디렉터리만 끝까지 읽는다. 트리는 고치지 않고 새로 읽은 노드를 돌려준다.
func duRescan(ctx context.Context, walker *duWalker, node *duNode, path string, full bool, floor uint64) (duDirRescan, bool) {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		// 지워졌거나 디렉터리가 아니게 됐다. 그 밖의 오류는 다음 폴링에 맡긴다.
		if err == nil || errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ENOTDIR) {
			return duDirRescan{node: node, gone: true}, true
		}
		return duDirRescan{}, false
	}
	own := uint64(stat.Blocks) * 512
	fresh := &duNode{name: node.name, parent: node.parent, dir: true, bytes: own, own: own, entries: 1}
	walker.ctx = ctx
	walker.stopped.Store(false)
	walker.skipped = nil
	walker.files.reset(duBrowseFiles, floor)
	owned := map[*duNode]bool{node: true}
	if full {
		duSubtree(node, owned)
	}
	released := walker.forget(owned)
	existing := map[string]bool{}
	oldFiles := map[string]bool{}
	if !full {
		for _, child := range node.children {
			if child.dir {
				existing[child.name] = true
			} else {
				oldFiles[child.name] = true
			}
		}
	}
	before := walker.directories.Load()
	for _, subdir := range walker.scan(duDir{node: fresh, path: path}, duReadBuffer()) {
		if !existing[subdir.node.name] {
			walker.sequential(subdir)
		}
	}
	if walker.stopped.Load() {
		return duDirRescan{}, false
	}
	rescan := duDirRescan{node: node, fresh: fresh, full: full, directories: walker.directories.Load() - before, recount: walker.orphans(released)}
	for _, file := range walker.files.heap {
		if file.parent == fresh && !full {
			if !oldFiles[file.name] {
				rescan.newBig = append(rescan.newBig, &duNode{name: file.name, bytes: file.bytes, total: file.bytes, entries: 1, count: 1})
			}
			continue
		}
		file.parent.bytes -= file.bytes
		file.parent.entries--
		file.parent.children = append(file.parent.children, &duNode{name: file.name, parent: file.parent, bytes: file.bytes, total: file.bytes, entries: 1, count: 1})
	}
	for _, child := range fresh.children {
		if child.dir && !existing[child.name] {
			duTotal(child)
		}
	}
	if !full {
		rescan.kept = map[*duNode]uint64{}
		for _, child := range node.children {
			if child.dir {
				continue
			}
			var file unix.Stat_t
			if unix.Lstat(duJoin(path, child.name), &file) != nil || file.Mode&unix.S_IFMT == unix.S_IFDIR {
				continue
			}
			// 다른 디렉터리가 센 hard link는 이 디렉터리의 합에 들지 않았다.
			if file.Nlink > 1 && walker.owner(uint64(file.Dev), file.Ino) != fresh {
				continue
			}
			rescan.kept[child] = uint64(file.Blocks) * 512
		}
	}
	return rescan, true
}

// forget은 nodes가 센 hard link에서 주인을 지우고 그 파일을 돌려준다. 그 디렉터리를 다시 읽으면 같은 파일을 다시 센다.
// nodes는 세지 않고 지나간 목록에서도 뺀다.
func (walker *duWalker) forget(nodes map[*duNode]bool) []duInode {
	walker.mu.Lock()
	defer walker.mu.Unlock()
	var released []duInode
	for key, link := range walker.seen {
		if nodes[link.owner] {
			link.owner = nil
			released = append(released, key)
		}
		link.others = slices.DeleteFunc(link.others, func(node *duNode) bool { return nodes[node] })
	}
	return released
}

// orphans는 released 중 다시 읽은 뒤에도 주인이 없는 파일을, 세지 않고 지나간 디렉터리로 돌려준다. 그 디렉터리를 다시
// 읽어야 남은 링크가 합계에 든다.
func (walker *duWalker) orphans(released []duInode) []*duNode {
	walker.mu.Lock()
	defer walker.mu.Unlock()
	var nodes []*duNode
	for _, key := range released {
		if link := walker.seen[key]; link != nil && link.owner == nil {
			nodes = append(nodes, link.others...)
		}
	}
	return nodes
}

// reown은 다시 읽을 때 쓴 노드의 hard link 기록을 실제 트리의 노드로 옮긴다.
func (walker *duWalker) reown(from, to *duNode) {
	walker.mu.Lock()
	defer walker.mu.Unlock()
	for _, link := range walker.seen {
		if link.owner == from {
			link.owner = to
		}
		for index, node := range link.others {
			if node == from {
				link.others[index] = to
			}
		}
	}
}

func (walker *duWalker) owner(dev, ino uint64) *duNode {
	walker.mu.Lock()
	defer walker.mu.Unlock()
	if link := walker.seen[duInode{dev: dev, ino: ino}]; link != nil {
		return link.owner
	}
	return nil
}

func (walker *duWalker) floor() uint64 { return walker.files.floor.Load() }

// duReadOthers는 node의 디렉터리에서 큰 파일로 남기지 않은 파일을 다시 읽어 큰 것부터 돌려준다. 탐색은 그 파일의 이름을
// 남기지 않는다. kept는 이미 줄로 둔 이름이다. 다른 디렉터리가 센 hard link는 이 디렉터리의 합에 들지 않았으므로 뺀다.
func duReadOthers(walker *duWalker, node *duNode, path string, kept map[string]bool) ([]*duNode, error) {
	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		name  string
		inode [2]uint64
		links uint64
		bytes uint64
	}
	var candidates []candidate
	// 큰 파일 줄로 둔 이름의 inode다. 같은 파일의 다른 이름은 탐색이 세지 않았다. 이름순이라 다른 이름이 먼저 올 수 있어 따로 모은다.
	linked := map[[2]uint64]bool{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		var stat unix.Stat_t
		if unix.Lstat(duJoin(path, entry.Name()), &stat) != nil || stat.Mode&unix.S_IFMT == unix.S_IFDIR {
			continue
		}
		item := candidate{name: entry.Name(), inode: [2]uint64{uint64(stat.Dev), stat.Ino}, links: uint64(stat.Nlink), bytes: uint64(stat.Blocks) * 512}
		if kept[item.name] {
			if item.links > 1 {
				linked[item.inode] = true
			}
			continue
		}
		candidates = append(candidates, item)
	}
	files := []*duNode{}
	for _, item := range candidates {
		if item.links > 1 {
			// 같은 디렉터리의 다른 이름이나 다른 디렉터리가 센 hard link는 이 디렉터리의 합에 들지 않았다.
			if linked[item.inode] || walker != nil && walker.owner(item.inode[0], item.inode[1]) != node {
				continue
			}
			linked[item.inode] = true
		}
		files = append(files, &duNode{name: item.name, parent: node, bytes: item.bytes, entries: 1, total: item.bytes, count: 1, base: item.bytes, known: true})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].bytes != files[j].bytes {
			return files[i].bytes > files[j].bytes
		}
		return files[i].name < files[j].name
	})
	return files, nil
}

// duRescanFull은 r 키로 고른 디렉터리의 하위 전체를 다시 읽는다. 제자리에서 커진 작은 파일은 이렇게만 잡힌다.
func duRescanFull(ctx context.Context, walker *duWalker, node *duNode, path, root string, floor uint64) duRefreshResult {
	result := duRefreshResult{started: time.Now(), manual: true}
	rescan, ok := duRescan(ctx, walker, node, path, true, floor)
	if ctx.Err() != nil {
		result.err = ctx.Err()
		return result
	}
	if ok {
		result.dirs = append(result.dirs, rescan)
	}
	result.usage, result.usageOK = duStatfs(root)
	result.duration = time.Since(result.started)
	return result
}

func duStatMtime(stat *unix.Stat_t) time.Time { return time.Unix(stat.Mtim.Unix()) }
