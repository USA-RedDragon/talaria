// SPDX-License-Identifier: (MIT OR GPL-2.0)
//
// fstrack: which files the processes of watched cgroups create.
//
// An attempt event comes from the security hook of each creating operation,
// which runs before the operation with the parent directory locked, so its
// "target existed" answer is exact and the full path is known. A result
// event comes from fexit on the vfs_* function that does the operation.
// Userspace pairs them per thread. Opens that create a file need no result:
// the kernel sets FMODE_CREATED only when the open made the inode.
//
// The hooks are BPF LSM programs when the kernel runs the bpf LSM, else
// fentry programs on the same security_path_* functions. Userspace loads one
// set.
//
// Every event reserves its own ring buffer slot and is built in place, then
// submitted or discarded exactly once. A shared per-CPU scratch buffer is not
// safe: these programs are preemptible, and two tasks on one CPU would mix
// their paths.
#include "vmlinux.h"
#include <bpf/bpf_helpers.h>
#include <bpf/bpf_tracing.h>
#include <bpf/bpf_core_read.h>

char LICENSE[] SEC("license") = "Dual MIT/GPL";

#define FMODE_CREATED (1u << 20)
#define BPF_NOEXIST 1
#define S_IFMT 00170000
#define S_IFREG 0100000
#define RENAME_EXCHANGE (1 << 1)

enum op {
	OP_OPEN_CREATE = 1,
	OP_MKDIR = 2,
	OP_MKNOD = 3,
	OP_SYMLINK = 4,
	OP_LINK = 5,
	OP_RENAME = 6,
	OP_UNLINK = 7,
	OP_RMDIR = 8,
};

enum kind { K_ATTEMPT = 1, K_RESULT = 2, K_CGMKDIR = 3, K_CGRMDIR = 4 };

enum flag {
	F_TARGET_EXISTED = 1,
	F_EXCHANGE = 2,
};

// PMAX is the longest path bpf_d_path writes, NMAX the longest name plus
// its NUL. Each path gets a region of RSIZE bytes: the walk builds a path
// backwards from WEND, and the slack after WEND keeps every read in bounds
// for the verifier.
#define PMAX 4096
#define NMAX 256
#define WEND (PMAX + NMAX)
#define RSIZE (PMAX + 2 * NMAX)
#define MAXDEPTH 40

struct hdr {
	__u64 seq;
	__u64 cgid;
	__s64 ret;
	__u32 kind;
	__u32 op;
	__u32 tid;
	__u32 tgid;
	__u32 uid;
	__u32 flags;
	__u16 off1;
	__u16 len1;
	__u16 off2;
	__u16 len2;
	char comm[16];
};

struct ev1 {
	struct hdr h;
	char data[RSIZE];
};

struct ev2 {
	struct hdr h;
	char data[2 * RSIZE];
};

struct watchval {
	__u64 lost;
	// 1 for a cgroup the programs adopted (see cgroup_mkdir), 0 for one
	// userspace registered.
	__u64 adopted;
};

struct {
	__uint(type, BPF_MAP_TYPE_RINGBUF);
	__uint(max_entries, 64 << 20);
} events SEC(".maps");

// The watched cgroup ids. The value counts the events of the cgroup that
// were lost: no ring buffer slot, or a path that could not be built.
struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 8192);
	__type(key, __u64);
	__type(value, struct watchval);
} watched SEC(".maps");

// Number of watches userspace registered. While it is 0 no cgroup is
// adopted.
struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 1);
	__type(key, __u32);
	__type(value, __u64);
} armed SEC(".maps");

// The sequence number of the last submitted event. Userspace reads it as a
// fence: once it has read every event up to the value it read, it has all
// events of processes that ended before.
struct {
	__uint(type, BPF_MAP_TYPE_ARRAY);
	__uint(max_entries, 1);
	__type(key, __u32);
	__type(value, __u64);
} seq SEC(".maps");

// 0: events submitted, 1: events lost.
struct {
	__uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
	__uint(max_entries, 2);
	__type(key, __u32);
	__type(value, __u64);
} stats SEC(".maps");

static __always_inline void bump(__u32 k)
{
	__u64 *v = bpf_map_lookup_elem(&stats, &k);
	if (v)
		*v += 1;
}

static __always_inline void lost(__u64 cg)
{
	struct watchval *v = bpf_map_lookup_elem(&watched, &cg);
	if (v)
		__sync_fetch_and_add(&v->lost, 1);
	bump(1);
}

// watching returns the watched cgroup the current task is in or under, 0
// for none.
static __always_inline __u64 watching(void)
{
	__u64 cur = bpf_get_current_cgroup_id();
	if (bpf_map_lookup_elem(&watched, &cur))
		return cur;
#pragma unroll
	for (int l = 1; l < 14; l++) {
		__u64 id = bpf_get_current_ancestor_cgroup_id(l);
		if (!id || id == cur)
			break;
		if (bpf_map_lookup_elem(&watched, &id))
			return id;
	}
	return 0;
}

static __always_inline void fill(struct hdr *h, __u32 kind, __u32 op, __u64 cg)
{
	__u64 pt = bpf_get_current_pid_tgid();
	h->seq = 0;
	h->cgid = cg;
	h->ret = 0;
	h->kind = kind;
	h->op = op;
	h->tid = (__u32)pt;
	h->tgid = pt >> 32;
	h->uid = (__u32)bpf_get_current_uid_gid();
	h->flags = 0;
	h->off1 = 0;
	h->len1 = 0;
	h->off2 = 0;
	h->len2 = 0;
	bpf_get_current_comm(h->comm, sizeof(h->comm));
}

static __always_inline __u64 next_seq(void)
{
	__u32 k = 0;
	__u64 *s = bpf_map_lookup_elem(&seq, &k);
	if (!s)
		return 0;
	return __sync_fetch_and_add(s, 1) + 1;
}

// dpath_join writes "<dir>/<name>" at the start of region with bpf_d_path.
// It returns 0 when the path cannot be built.
static __always_inline int dpath_join(char *region, const struct path *dir, struct dentry *d, __u16 *off,
				      __u16 *len)
{
	long n = bpf_d_path((struct path *)dir, region, PMAX);
	if (n <= 0 || n > PMAX)
		return 0;
	__u32 q;
	if (n == 2) {
		q = 1; // the root: "/" + name
	} else {
		__u32 p = n - 1;
		if (p >= PMAX)
			return 0;
		region[p] = '/';
		q = p + 1;
	}
	if (q > PMAX)
		return 0;
	const unsigned char *name = BPF_CORE_READ(d, d_name.name);
	long m = bpf_probe_read_kernel_str(&region[q], NMAX, name);
	if (m <= 1)
		return 0;
	*off = 0;
	*len = q + m - 1;
	return 1;
}

// prepend puts "/<name of d>" before region[*pos].
static __always_inline int prepend(char *region, __u32 *pos, struct dentry *d)
{
	__u32 n = BPF_CORE_READ(d, d_name.len);
	const unsigned char *name = BPF_CORE_READ(d, d_name.name);
	if (n == 0 || n >= NMAX)
		return 0;
	__u32 p = *pos;
	if (p > WEND || p < n + 1)
		return 0;
	p -= n;
	// clang knows p >= 1 here and would drop the check the verifier needs.
	barrier_var(p);
	if (p > WEND)
		return 0;
	if (bpf_probe_read_kernel(&region[p], n & (NMAX - 1), name))
		return 0;
	p -= 1;
	barrier_var(p);
	if (p > WEND)
		return 0;
	region[p] = '/';
	*pos = p;
	return 1;
}

struct walk {
	struct dentry *d;
	struct mount *m;
	__u32 n;
	int ok;
	struct dentry *names[MAXDEPTH];
};

// walk_step goes one dentry up, or across one mount, and records the
// dentries whose names make the path. It runs under bpf_loop, so the
// verifier checks it once, whatever the depth.
static long walk_step(__u64 i, struct walk *w)
{
	struct mount *m = w->m;
	struct vfsmount *vm = (void *)m + bpf_core_field_offset(struct mount, mnt);
	struct dentry *d = w->d;
	if (d == BPF_CORE_READ(vm, mnt_root)) {
		struct mount *parent = BPF_CORE_READ(m, mnt_parent);
		if (parent == m) {
			w->ok = 1;
			return 1;
		}
		w->d = BPF_CORE_READ(m, mnt_mountpoint);
		w->m = parent;
		return 0;
	}
	struct dentry *up = BPF_CORE_READ(d, d_parent);
	if (up == d) {
		w->ok = 1;
		return 1;
	}
	__u32 k = w->n;
	if (k >= MAXDEPTH)
		return 1;
	w->names[k] = d;
	w->n = k + 1;
	w->d = up;
	return 0;
}

// walk_join writes "<dir>/<name>" ending at region[WEND] by walking the
// dentries and mounts up to the root, for hooks where bpf_d_path is not
// allowed.
static __always_inline int walk_join(char *region, const struct path *dir, struct dentry *leaf, __u16 *off,
				     __u16 *len)
{
	struct walk w = {};
	w.d = BPF_CORE_READ(dir, dentry);
	w.m = (void *)BPF_CORE_READ(dir, mnt) - bpf_core_field_offset(struct mount, mnt);
	bpf_loop(2 * MAXDEPTH, walk_step, &w, 0);
	if (!w.ok)
		return 0;
	__u32 pos = WEND;
	region[WEND] = 0;
	if (!prepend(region, &pos, leaf))
		return 0;
	for (int i = 0; i < MAXDEPTH; i++) {
		if (i >= w.n)
			break;
		if (!prepend(region, &pos, w.names[i]))
			return 0;
	}
	*off = pos;
	*len = WEND - pos;
	return 1;
}

// one_path sends an attempt event with one path, "<dir>/<name of d>".
static __always_inline void one_path(__u32 op, const struct path *dir, struct dentry *d, int walk, __u32 flags)
{
	__u64 cg = watching();
	if (!cg)
		return;
	struct ev1 *e = bpf_ringbuf_reserve(&events, sizeof(struct ev1), 0);
	if (!e) {
		lost(cg);
		return;
	}
	fill(&e->h, K_ATTEMPT, op, cg);
	e->h.flags = flags;
	__u16 off = 0, len = 0;
	int ok = walk ? walk_join(e->data, dir, d, &off, &len) : dpath_join(e->data, dir, d, &off, &len);
	if (!ok) {
		bpf_ringbuf_discard(e, 0);
		lost(cg);
		return;
	}
	e->h.off1 = off;
	e->h.len1 = len;
	e->h.seq = next_seq();
	bpf_ringbuf_submit(e, 0);
	bump(0);
}

static __always_inline void open_create(struct file *f)
{
	if (!(BPF_CORE_READ(f, f_mode) & FMODE_CREATED))
		return;
	__u64 cg = watching();
	if (!cg)
		return;
	struct ev1 *e = bpf_ringbuf_reserve(&events, sizeof(struct ev1), 0);
	if (!e) {
		lost(cg);
		return;
	}
	fill(&e->h, K_ATTEMPT, OP_OPEN_CREATE, cg);
	long n = bpf_d_path(&f->f_path, e->data, PMAX);
	if (n <= 1 || n > PMAX) {
		bpf_ringbuf_discard(e, 0);
		lost(cg);
		return;
	}
	e->h.len1 = n - 1;
	e->h.seq = next_seq();
	bpf_ringbuf_submit(e, 0);
	bump(0);
}

static __always_inline void rename(const struct path *od, struct dentry *o, const struct path *nd,
				   struct dentry *n, unsigned int rflags, int walk)
{
	__u64 cg = watching();
	if (!cg)
		return;
	__u32 flags = 0;
	if (BPF_CORE_READ(n, d_inode))
		flags |= F_TARGET_EXISTED;
	if (rflags & RENAME_EXCHANGE)
		flags |= F_EXCHANGE;
	struct ev2 *e = bpf_ringbuf_reserve(&events, sizeof(struct ev2), 0);
	if (!e) {
		lost(cg);
		return;
	}
	fill(&e->h, K_ATTEMPT, OP_RENAME, cg);
	e->h.flags = flags;
	__u16 off1 = 0, len1 = 0, off2 = 0, len2 = 0;
	int ok;
	if (walk)
		ok = walk_join(e->data, od, o, &off1, &len1) && walk_join(&e->data[RSIZE], nd, n, &off2, &len2);
	else
		ok = dpath_join(e->data, od, o, &off1, &len1) && dpath_join(&e->data[RSIZE], nd, n, &off2, &len2);
	if (!ok) {
		bpf_ringbuf_discard(e, 0);
		lost(cg);
		return;
	}
	e->h.off1 = off1;
	e->h.len1 = len1;
	e->h.off2 = RSIZE + off2;
	e->h.len2 = len2;
	e->h.seq = next_seq();
	bpf_ringbuf_submit(e, 0);
	bump(0);
}

// is_file is true for a mknod of a regular file. An open with O_CREAT also
// runs the mknod hook; file_open reports those. mknod(2) of a regular file
// is not reported.
static __always_inline int is_file(umode_t mode)
{
	return (mode & S_IFMT) == S_IFREG || (mode & S_IFMT) == 0;
}

// ---- BPF LSM hooks ----

SEC("lsm/file_open")
int BPF_PROG(lsm_file_open, struct file *f)
{
	open_create(f);
	return 0;
}

SEC("lsm/path_mkdir")
int BPF_PROG(lsm_mkdir, const struct path *dir, struct dentry *d, umode_t mode)
{
	one_path(OP_MKDIR, dir, d, 0, 0);
	return 0;
}

// mknod is not on the bpf_d_path list; its path is walked.
SEC("lsm/path_mknod")
int BPF_PROG(lsm_mknod, const struct path *dir, struct dentry *d, umode_t mode, unsigned int dev)
{
	if (!is_file(mode))
		one_path(OP_MKNOD, dir, d, 1, 0);
	return 0;
}

SEC("lsm/path_symlink")
int BPF_PROG(lsm_symlink, const struct path *dir, struct dentry *d, const char *old)
{
	one_path(OP_SYMLINK, dir, d, 0, 0);
	return 0;
}

SEC("lsm/path_link")
int BPF_PROG(lsm_link, struct dentry *old, const struct path *dir, struct dentry *d)
{
	one_path(OP_LINK, dir, d, 0, BPF_CORE_READ(d, d_inode) ? F_TARGET_EXISTED : 0);
	return 0;
}

SEC("lsm/path_rename")
int BPF_PROG(lsm_rename, const struct path *od, struct dentry *o, const struct path *nd, struct dentry *n,
	     unsigned int flags)
{
	rename(od, o, nd, n, flags, 0);
	return 0;
}

SEC("lsm/path_unlink")
int BPF_PROG(lsm_unlink, const struct path *dir, struct dentry *d)
{
	one_path(OP_UNLINK, dir, d, 0, 0);
	return 0;
}

SEC("lsm/path_rmdir")
int BPF_PROG(lsm_rmdir, const struct path *dir, struct dentry *d)
{
	one_path(OP_RMDIR, dir, d, 0, 0);
	return 0;
}

// ---- fentry on the security functions, without the bpf LSM ----
// bpf_d_path is allowed only in security_file_open here; the other paths
// are walked.

SEC("fentry/security_file_open")
int BPF_PROG(fe_file_open, struct file *f)
{
	open_create(f);
	return 0;
}

SEC("fentry/security_path_mkdir")
int BPF_PROG(fe_mkdir, const struct path *dir, struct dentry *d, umode_t mode)
{
	one_path(OP_MKDIR, dir, d, 1, 0);
	return 0;
}

SEC("fentry/security_path_mknod")
int BPF_PROG(fe_mknod, const struct path *dir, struct dentry *d, umode_t mode, unsigned int dev)
{
	if (!is_file(mode))
		one_path(OP_MKNOD, dir, d, 1, 0);
	return 0;
}

SEC("fentry/security_path_symlink")
int BPF_PROG(fe_symlink, const struct path *dir, struct dentry *d, const char *old)
{
	one_path(OP_SYMLINK, dir, d, 1, 0);
	return 0;
}

SEC("fentry/security_path_link")
int BPF_PROG(fe_link, struct dentry *old, const struct path *dir, struct dentry *d)
{
	one_path(OP_LINK, dir, d, 1, BPF_CORE_READ(d, d_inode) ? F_TARGET_EXISTED : 0);
	return 0;
}

SEC("fentry/security_path_rename")
int BPF_PROG(fe_rename, const struct path *od, struct dentry *o, const struct path *nd, struct dentry *n,
	     unsigned int flags)
{
	rename(od, o, nd, n, flags, 1);
	return 0;
}

SEC("fentry/security_path_unlink")
int BPF_PROG(fe_unlink, const struct path *dir, struct dentry *d)
{
	one_path(OP_UNLINK, dir, d, 1, 0);
	return 0;
}

SEC("fentry/security_path_rmdir")
int BPF_PROG(fe_rmdir, const struct path *dir, struct dentry *d)
{
	one_path(OP_RMDIR, dir, d, 1, 0);
	return 0;
}

// ---- results ----

// errno_of turns a vfs_* return value into 0 or a negative errno. It reads
// the raw return register, so it works whatever the function's arguments
// are: an int error is sign- or zero-extended, an error pointer is in the
// top page, and a real pointer is success.
static __always_inline __s64 errno_of(__u64 r)
{
	if (r >= (__u64)-4095)
		return (__s64)r;
	if ((r >> 32) == 0 && (__u32)r >= (__u32)-4095)
		return (__s32)(__u32)r;
	return 0;
}

static __always_inline void result(__u32 op, void *ctx)
{
	__u64 cg = watching();
	if (!cg)
		return;
	__u64 r = 0;
	bpf_get_func_ret(ctx, &r);
	struct hdr *e = bpf_ringbuf_reserve(&events, sizeof(struct hdr), 0);
	if (!e) {
		lost(cg);
		return;
	}
	fill(e, K_RESULT, op, cg);
	e->ret = errno_of(r);
	e->seq = next_seq();
	bpf_ringbuf_submit(e, 0);
	bump(0);
}

SEC("fexit/vfs_mkdir")
int x_mkdir(__u64 *ctx)
{
	result(OP_MKDIR, ctx);
	return 0;
}

SEC("fexit/vfs_mknod")
int x_mknod(__u64 *ctx)
{
	result(OP_MKNOD, ctx);
	return 0;
}

SEC("fexit/vfs_symlink")
int x_symlink(__u64 *ctx)
{
	result(OP_SYMLINK, ctx);
	return 0;
}

SEC("fexit/vfs_link")
int x_link(__u64 *ctx)
{
	result(OP_LINK, ctx);
	return 0;
}

SEC("fexit/vfs_rename")
int x_rename(__u64 *ctx)
{
	result(OP_RENAME, ctx);
	return 0;
}

SEC("fexit/vfs_unlink")
int x_unlink(__u64 *ctx)
{
	result(OP_UNLINK, ctx);
	return 0;
}

SEC("fexit/vfs_rmdir")
int x_rmdir(__u64 *ctx)
{
	result(OP_RMDIR, ctx);
	return 0;
}

// ---- cgroups made while a watch runs ----
//
// A command can start work outside its own cgroup: systemd-run --user asks
// the user manager, which forks the unit into a new cgroup of its own, and
// docker asks the daemon, which does the same for the container. Their
// creations are not under the watched cgroup. While any watch is active
// every new cgroup is put in the watched map at once, so not one event of
// its processes is missed, and reported to userspace, which keeps the ones
// that belong to a watched command and unwatches the rest. The programs
// never decide what belongs to whom.

static __always_inline void cgroup_event(__u32 kind, struct cgroup *cgrp, const char *path)
{
	__u64 id = BPF_CORE_READ(cgrp, kn, id);
	struct ev1 *e = bpf_ringbuf_reserve(&events, sizeof(struct ev1), 0);
	if (!e) {
		bump(1);
		return;
	}
	fill(&e->h, kind, 0, id);
	long n = bpf_probe_read_kernel_str(e->data, PMAX, path);
	if (n > 1)
		e->h.len1 = n - 1;
	e->h.seq = next_seq();
	bpf_ringbuf_submit(e, 0);
	bump(0);
}

SEC("tp_btf/cgroup_mkdir")
int BPF_PROG(on_cgroup_mkdir, struct cgroup *cgrp, const char *path)
{
	__u32 k = 0;
	__u64 *a = bpf_map_lookup_elem(&armed, &k);
	if (!a || !*a)
		return 0;
	__u64 id = BPF_CORE_READ(cgrp, kn, id);
	struct watchval v = { .adopted = 1 };
	bpf_map_update_elem(&watched, &id, &v, BPF_NOEXIST);
	cgroup_event(K_CGMKDIR, cgrp, path);
	return 0;
}

SEC("tp_btf/cgroup_rmdir")
int BPF_PROG(on_cgroup_rmdir, struct cgroup *cgrp, const char *path)
{
	__u64 id = BPF_CORE_READ(cgrp, kn, id);
	if (!bpf_map_lookup_elem(&watched, &id))
		return 0;
	cgroup_event(K_CGRMDIR, cgrp, path);
	return 0;
}
