<script lang="ts">
  import { timeAgo, type AdminApproval } from "./api";

  interface Props {
    approvals: AdminApproval[];
    loading: boolean;
    error: string;
    now: number;
    ondecide: (approval: AdminApproval, decision: "approve" | "deny") => Promise<void>;
    onclear: () => Promise<void>;
  }
  let { approvals, loading, error, now, ondecide, onclear }: Props = $props();

  let deciding = $state<Set<string>>(new Set());
  const pending = $derived(approvals.filter((item) => item.status === "pending"));
  const history = $derived(approvals.filter((item) => item.status !== "pending"));

  async function decide(approval: AdminApproval, decision: "approve" | "deny") {
    deciding = new Set(deciding).add(approval.id);
    try {
      await ondecide(approval, decision);
    } finally {
      const next = new Set(deciding);
      next.delete(approval.id);
      deciding = next;
    }
  }

  function args(approval: AdminApproval) {
    try {
      return JSON.stringify(approval.args ?? {}, null, 2);
    } catch {
      return String(approval.args);
    }
  }

  const statusLabel: Record<string, [string, string]> = {
    approved: ["Disetujui", "bg-success/10 text-success"],
    denied: ["Ditolak", "bg-danger/10 text-danger"],
    expired: ["Kedaluwarsa", "bg-surface-active text-fg-subtle"],
    cancelled: ["Dibatalkan", "bg-surface-active text-fg-subtle"],
  };
</script>

<div class="space-y-5">
  <section class="rounded-xl border border-line bg-surface-raised">
    <header class="flex items-center justify-between gap-2 border-b border-line px-4 py-3">
      <div>
        <h2 class="text-sm font-semibold">Menunggu persetujuan</h2>
        <p class="text-xs text-fg-subtle">Permintaan dari client MCP untuk tool yang perlu persetujuan. Kedaluwarsa otomatis setelah 10 menit.</p>
      </div>
      <span class={["rounded px-1.5 py-0.5 text-[11px] font-medium", pending.length ? "bg-warning/10 text-warning" : "bg-surface-active text-fg-subtle"]}>{pending.length}</span>
    </header>
    {#if error}<p class="border-b border-line bg-danger/5 px-4 py-2 text-sm text-danger" role="alert">{error}</p>{/if}
    {#if loading}
      <div class="space-y-3 p-4" aria-busy="true" aria-label="Memuat approval">
        {#each Array(2) as _, index (index)}
          <div class="space-y-3 rounded-lg border border-line p-4"><div class="flex items-center gap-2"><div class="h-3.5 w-32 animate-pulse rounded bg-surface-active"></div><div class="h-3.5 w-12 animate-pulse rounded bg-surface-active"></div><div class="ml-auto h-3 w-16 animate-pulse rounded bg-surface-active"></div></div><div class="h-16 animate-pulse rounded-md bg-surface-active"></div><div class="flex justify-end gap-2"><div class="h-8 w-20 animate-pulse rounded-md bg-surface-active"></div><div class="h-8 w-24 animate-pulse rounded-md bg-surface-active"></div></div></div>
        {/each}
      </div>
    {:else if !pending.length}
      <div class="flex flex-col items-center px-4 py-10 text-center">
        <span class="grid h-10 w-10 place-items-center rounded-xl border border-line bg-surface-hover text-fg-subtle">
          <svg viewBox="0 0 24 24" class="h-5 w-5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M20 13c0 5-3.5 7.5-7.66 8.95a1 1 0 0 1-.67-.01C7.5 20.5 4 18 4 13V6a1 1 0 0 1 1-1c2 0 4.5-1.2 6.24-2.72a1.17 1.17 0 0 1 1.52 0C14.51 3.81 17 5 19 5a1 1 0 0 1 1 1z"/><path d="m9 12 2 2 4-4"/></svg>
        </span>
        <p class="mt-3 text-sm font-medium">Tidak ada yang menunggu</p>
        <p class="mt-1 max-w-sm text-xs text-fg-subtle">Saat client MCP memanggil tool yang perlu persetujuan, permintaannya muncul di sini dan di Toolsmith Console. Setujui dari mana saja.</p>
      </div>
    {:else}
      <ul class="space-y-3 p-4">
        {#each pending as approval (approval.id)}
          <li class="rounded-lg border border-warning/30 bg-warning/[0.03]">
            <div class="flex flex-wrap items-center gap-2 px-4 pt-3">
              <span class="font-mono text-sm font-semibold">{approval.tool}</span>
              <span class={["rounded px-1.5 py-0.5 text-[10px] font-medium leading-none", approval.risk === "high" ? "bg-danger/10 text-danger" : "bg-warning/10 text-warning"]}>{approval.risk}</span>
              <span class="ml-auto text-xs text-fg-faint" title={new Date(approval.createdAt).toLocaleString("id-ID")}>{timeAgo(approval.createdAt, now)}</span>
            </div>
            {#if approval.reason}<p class="px-4 pt-1 text-xs text-fg-subtle">{approval.reason}</p>{/if}
            <pre class="mx-4 mt-2 max-h-56 overflow-auto rounded-md border border-line bg-canvas p-3 font-mono text-xs leading-5 text-fg-muted">{args(approval)}</pre>
            <div class="flex flex-wrap items-center justify-end gap-2 px-4 py-3">
              {#if approval.sessionId}<span class="mr-auto w-full font-mono sm:w-auto text-[11px] text-fg-faint" title="Session MCP">sesi {approval.sessionId.slice(0, 8)}</span>{/if}
              <button type="button" disabled={deciding.has(approval.id)} class="h-10 flex-1 rounded-md border border-danger/30 px-3 text-sm font-medium text-danger transition-colors hover:bg-danger/10 disabled:opacity-50 sm:h-8 sm:flex-none" onclick={() => decide(approval, "deny")}>Tolak</button>
              <button type="button" disabled={deciding.has(approval.id)} class="h-10 flex-1 rounded-md bg-accent px-3 text-sm font-medium text-accent-fg transition-colors hover:bg-accent-hover disabled:opacity-50 sm:h-8 sm:flex-none" onclick={() => decide(approval, "approve")}>Setujui</button>
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </section>

  <section class="rounded-xl border border-line bg-surface-raised">
    <header class="flex items-center justify-between gap-2 border-b border-line px-4 py-3">
      <h2 class="text-sm font-semibold">Riwayat</h2>
      <button type="button" disabled={!history.length} class="h-7 rounded-md border border-line px-2.5 text-xs font-medium text-fg-muted transition-colors hover:bg-surface-hover hover:text-fg disabled:opacity-50" onclick={() => void onclear()}>Bersihkan</button>
    </header>
    {#if loading}
      <div class="divide-y divide-line" aria-busy="true">
        {#each Array(3) as _, index (index)}<div class="flex items-center gap-3 px-4 py-3"><div class="h-3 w-32 animate-pulse rounded bg-surface-active"></div><div class="ml-auto h-4 w-20 animate-pulse rounded bg-surface-active"></div></div>{/each}
      </div>
    {:else if !history.length}
      <p class="px-4 py-6 text-center text-sm text-fg-subtle">Belum ada riwayat sejak server terakhir dijalankan.</p>
    {:else}
      <ul class="divide-y divide-line">
        {#each history as approval (approval.id)}
          {@const [label, cls] = statusLabel[approval.status] ?? [approval.status, "bg-surface-active text-fg-subtle"]}
          <li class="flex flex-wrap items-center gap-x-3 gap-y-1 px-4 py-2.5">
            <span class="font-mono text-[13px]">{approval.tool}</span>
            <span class="truncate text-xs text-fg-faint">{Object.keys(approval.args ?? {}).join(", ")}</span>
            <span class={["ml-auto rounded px-1.5 py-0.5 text-[11px] font-medium", cls]}>{label}</span>
            <span class="w-20 text-right text-xs text-fg-faint">{timeAgo(approval.updatedAt, now)}</span>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
</div>
