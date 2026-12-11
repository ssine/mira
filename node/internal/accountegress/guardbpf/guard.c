// SPDX-License-Identifier: Dual BSD/GPL
// Programs attach only to a dedicated account cgroup. The socket-family LSM
// hook first checks the cgroup ID before reading any process metadata.
// Only registered engine binaries (and root-only host/probe wrappers) are
// enforced; all other tool subprocesses get normal network access, with
// connections to the account gateway redirected to the tool listener.
#include <linux/bpf.h>
#define SEC(s) __attribute__((section(s), used))
#define CORE __attribute__((preserve_access_index))
typedef unsigned int u32;
typedef unsigned long long u64;
struct super_block {
  u32 s_dev;
} CORE;
struct inode {
  unsigned long i_ino;
  struct super_block *i_sb;
} CORE;
struct dentry {
  struct inode *d_inode;
} CORE;
struct path {
  struct dentry *dentry;
} CORE;
struct file {
  struct path f_path;
} CORE;
struct mm_struct {
  struct file *exe_file;
} CORE;
struct kernfs_node {
  u64 id;
} CORE;
struct cgroup {
  struct kernfs_node *kn;
} CORE;
struct css_set {
  struct cgroup *dfl_cgrp;
} CORE;
struct task_struct {
  struct task_struct *group_leader;
  u64 start_boottime;
  struct mm_struct *mm;
  struct task_struct *real_parent;
  struct css_set *cgroups;
} CORE;
struct key {
  u64 ino;
  u32 dev, pad;
};
struct cfg {
  u64 cgid;
  u32 port, tool_port;
};
struct address {
  u32 words[4];
};
struct resolver_key {
  struct address addr;
  u32 family;
};
struct owner {
  u64 born;
  u32 pid, pad;
};
struct event {
  u64 ns;
  struct owner owner;
  u32 kind, protocol, port, pad;
  struct address dst;
};
struct {
  int (*type)[BPF_MAP_TYPE_ARRAY];
  int (*max_entries)[1];
  u32 *key;
  struct cfg *value;
} config SEC(".maps");
struct {
  int (*type)[BPF_MAP_TYPE_HASH];
  int (*max_entries)[64];
  struct key *key;
  u32 *value;
} engines SEC(".maps");
struct {
  int (*type)[BPF_MAP_TYPE_HASH];
  int (*max_entries)[16];
  struct resolver_key *key;
  u32 *value;
} resolvers SEC(".maps");
struct {
  int (*type)[BPF_MAP_TYPE_RINGBUF];
  int (*max_entries)[131072];
} events SEC(".maps");
struct {
  int (*type)[BPF_MAP_TYPE_ARRAY];
  int (*max_entries)[1];
  u32 *key;
  u64 *value;
} lost SEC(".maps");
struct {
  int (*type)[BPF_MAP_TYPE_LRU_HASH];
  int (*max_entries)[2048];
  u64 *key;
  struct owner *value;
} dns_owners SEC(".maps");
struct dns_event {
  struct event head;
  u32 len;
  unsigned char packet[1232];
};
static u64 (*cookie)(void *) = (void *)BPF_FUNC_get_socket_cookie;
static long (*put)(void *, const void *, const void *,
                   u64) = (void *)BPF_FUNC_map_update_elem;
static long (*skb_read)(void *, u32, void *,
                        u32) = (void *)BPF_FUNC_skb_load_bytes;
static void *(*reserve)(void *, u64, u64) = (void *)BPF_FUNC_ringbuf_reserve;
static void (*submit)(void *, u64) = (void *)BPF_FUNC_ringbuf_submit;
static void (*discard)(void *, u64) = (void *)BPF_FUNC_ringbuf_discard;
static void *(*lookup)(void *, const void *) = (void *)BPF_FUNC_map_lookup_elem;
static struct task_struct *(*current)(void) = (void *)
    BPF_FUNC_get_current_task_btf;
static u64 (*cgid)(void) = (void *)BPF_FUNC_get_current_cgroup_id;
static u64 (*pid)(void) = (void *)BPF_FUNC_get_current_pid_tgid;
static u64 (*ktime)(void) = (void *)BPF_FUNC_ktime_get_ns;
static long (*emit)(void *, void *, u64, u64) = (void *)BPF_FUNC_ringbuf_output;
static __always_inline int audit(u32 kind, u32 proto, u32 port,
                                 struct address *ip) {
  struct event ev = {.ns = ktime(),
                     .owner = {.born = current()->group_leader->start_boottime,
                               .pid = pid() >> 32},
                     .kind = kind,
                     .protocol = proto,
                     .port = port};
  if (ip)
    ev.dst = *ip;
  if (emit(&events, &ev, sizeof(ev), 0)) {
    u32 k = 0;
    u64 *n = lookup(&lost, &k);
    if (n)
      __sync_fetch_and_add(n, 1);
  }
  return 0;
}
static __always_inline struct cfg *policy(void) {
  u32 k = 0;
  return lookup(&config, &k);
}
// Enforce only the bound engine executable itself (value 1) and root-only
// host/probe wrappers whose parent sits outside this cgroup (value 2).
// All other subprocesses and tool invocations run with normal network access.
static __always_inline int is_cgroup_root(struct task_struct *t, struct cfg *c) {
  struct task_struct *parent = t->real_parent;
  if (!parent || !parent->cgroups || !parent->cgroups->dfl_cgrp ||
      !parent->cgroups->dfl_cgrp->kn)
    return 1;
  return parent->cgroups->dfl_cgrp->kn->id != c->cgid;
}
static __always_inline int enforced(struct cfg *c) {
  if (!c)
    return 1;
  struct task_struct *t = current()->group_leader;
  if (!t)
    return 1;
  struct mm_struct *m = t->mm;
  if (!m || !m->exe_file)
    return 1;
  struct dentry *d = m->exe_file->f_path.dentry;
  if (!d || !d->d_inode || !d->d_inode->i_sb)
    return 1;
  struct key k = {.ino = d->d_inode->i_ino, .dev = d->d_inode->i_sb->s_dev};
  u32 *r = lookup(&engines, &k);
  if (!r)
    return 0;
  if (*r == 1)
    return 1;
  if (*r == 2)
    return is_cgroup_root(t, c);
  return 0;
}
static __always_inline int check(struct bpf_sock_addr *a, int v6) {
  struct cfg *c = policy();
  if (!c)
    return 0;
  struct address addr = {};
  if (v6)
    __builtin_memcpy(addr.words, a->user_ip6, 16);
  else
    addr.words[0] = a->user_ip4;
  if (!enforced(c)) {
    if (!v6 && a->protocol == 6 &&
        a->user_ip4 == __builtin_bswap32(0x7f000001) && a->user_port == c->port)
      a->user_ip4 = __builtin_bswap32(0x7f000002);
    return 1;
  }
  if (!v6 && a->protocol == 6 && a->user_ip4 == __builtin_bswap32(0x7f000001) &&
      a->user_port == c->port)
    return 1;
  struct resolver_key resolver = {.addr = addr, .family = v6 ? 6 : 4};
  if ((a->protocol == 6 || a->protocol == 17) &&
      a->user_port == __builtin_bswap16(53) && lookup(&resolvers, &resolver)) {
    if (a->protocol == 17) {
      u64 key = cookie(a);
      struct owner o = {.born = current()->group_leader->start_boottime,
                        .pid = pid() >> 32};
      put(&dns_owners, &key, &o, BPF_ANY);
    }
    return 1;
  }
  return audit(v6 ? 6 : 4, a->protocol,
               __builtin_bswap16((unsigned short)a->user_port), &addr);
}
SEC("cgroup/connect4") int connect4(struct bpf_sock_addr *a) {
  return check(a, 0);
}
SEC("cgroup/connect6") int connect6(struct bpf_sock_addr *a) {
  return check(a, 1);
}
SEC("cgroup/sendmsg4") int send4(struct bpf_sock_addr *a) {
  return check(a, 0);
}
SEC("cgroup/sendmsg6") int send6(struct bpf_sock_addr *a) {
  return check(a, 1);
}
SEC("cgroup/connect_unix") int local_connect(struct bpf_sock_addr *a) {
  return enforced(policy()) ? audit(1, 0, 0, 0) : 1;
}
SEC("cgroup/sendmsg_unix") int local_send(struct bpf_sock_addr *a) {
  return enforced(policy()) ? audit(1, 0, 0, 0) : 1;
}
static __always_inline long denied(void) {
  long v;
  asm volatile("%0 = -1" : "=r"(v));
  return v;
}
SEC("lsm/socket_create") long family(u64 *args) {
  long previous = (int)args[4];
  if (previous) {
    // LSM hooks return zero or a negative errno. Older verifiers require the
    // bound to be visible even when chaining a preceding LSM's decision.
    if (previous < -4095 || previous > 0)
      return denied();
    return previous;
  }
  struct cfg *c = policy();
  if (!c || cgid() != c->cgid || !enforced(c))
    return 0;
  int f = args[0], t = args[1] & 15, p = args[2];
  if (f == 1 && (t == 1 || t == 5))
    return 0;
  if ((f == 2 || f == 10) &&
      ((t == 1 && (p == 0 || p == 6)) || (t == 2 && (p == 0 || p == 17))))
    return 0;
  audit(0, p, 0, 0);
  return denied();
}
// Observe only answers received by an engine socket that queried its configured
// resolver. Unsupported formats (fragments, TCP or encryption) have no
// inference.
SEC("cgroup_skb/ingress") int dns_answer(struct __sk_buff *s) {
  u64 key = cookie(s);
  struct owner *o = lookup(&dns_owners, &key);
  if (!o)
    return 1;
  unsigned char first[10];
  if (skb_read(s, 0, first, sizeof(first)))
    return 1;
  u32 off;
  if ((first[0] >> 4) == 4) {
    if (first[9] != 17 || (first[6] & 0x3f) || first[7])
      return 1;
    off = (first[0] & 15) * 4;
    if (off < 20)
      return 1;
  } else if ((first[0] >> 4) == 6) {
    if (first[6] != 17)
      return 1;
    off = 40;
  } else
    return 1;
  unsigned char udp[8];
  if (skb_read(s, off, udp, 8) || udp[0] || udp[1] != 53)
    return 1;
  u32 len = ((u32)udp[4] << 8 | udp[5]);
  if (len < 20 || len > 1240)
    return 1;
  len -= 8;
  struct dns_event *e = reserve(&events, sizeof(*e), 0);
  if (!e) {
    u32 k = 0;
    u64 *n = lookup(&lost, &k);
    if (n)
      __sync_fetch_and_add(n, 1);
    return 1;
  }
  e->head =
      (struct event){.ns = ktime(), .owner = *o, .kind = 53, .protocol = 17};
  e->len = len;
  if (skb_read(s, off + 8, e->packet, len)) {
    discard(e, 0);
    return 1;
  }
  submit(e, 0);
  return 1;
}
char mira_license[] SEC("license") = "Dual BSD/GPL";
