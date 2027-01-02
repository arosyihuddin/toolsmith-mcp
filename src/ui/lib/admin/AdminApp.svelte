<script lang="ts">
  import { onMount } from "svelte";
  import BrandMark from "../components/BrandMark.svelte";
  import Icon from "./Icon.svelte";
  import UserMenu from "./UserMenu.svelte";
  import ToolsPanel from "./ToolsPanel.svelte";
  import ApprovalsPanel from "./ApprovalsPanel.svelte";
  import CredentialsPanel from "./CredentialsPanel.svelte";
  import ProjectsPanel from "./ProjectsPanel.svelte";
  import SkillsPanel from "./SkillsPanel.svelte";
  import { AdminApi, type AdminApproval } from "./api";

  interface Props {
    username: string;
    csrfToken: string;
    busy: boolean;
    onlogout: () => void;
    ontoast: (message: string) => void;
  }
  let { username, csrfToken, busy, onlogout, ontoast }: Props = $props();

  type Tab = "overview" | "projects" | "skills" | "tools" | "approvals" | "credentials";
  const tabs: { id: Tab; label: string; short: string; icon: string; description: string }[] = [
    { id: "overview", label: "Ringkasan", short: "Ringkasan", icon: "home", description: "Koneksi server ini dan API token." },
    { id: "projects", label: "Proyek", short: "Proyek", icon: "folder", description: "Konteks proyek yang dibagikan ke semua agent: ringkasan, memori, serah terima, todo, dan sinkronisasi." },
    { id: "skills", label: "Skill", short: "Skill", icon: "sparkles", description: "Skill dipasang sekali dan dipakai semua agent. Atur skill mana yang aktif untuk tiap proyek di panel Proyek." },
    { id: "tools", label: "Izin tool", short: "Tool", icon: "wrench", description: "Ditegakkan server ini untuk semua client MCP. Perubahan langsung terlihat juga di Toolsmith Console." },
    { id: "approvals", label: "Approval", short: "Approval", icon: "shield", description: "Setujui atau tolak pemanggilan tool. Keputusan dari sini atau dari Console sama-sama berlaku." },
    { id: "credentials", label: "Akun browser", short: "Akun", icon: "key", description: "Akun yang bisa diisi Toolsmith extension ke halaman login. AI hanya melihat nama akunnya." },
  ];
  const fromHash = (): Tab => {
    const hash = typeof location === "undefined" ? "" : location.hash.slice(1);
    return tabs.some((item) => item.id === hash) ? (hash as Tab) : "overview";
  };
  let tab = $state<Tab>(fromHash());
  const current = $derived(tabs.find((item) => item.id === tab)!);

  const api = new AdminApi();
  let approvals = $state<AdminApproval[]>([]);
  let approvalsLoading = $state(true);
  let approvalsError = $state("");
  let now = $state(Date.now());

  let apiToken = $state("");
  let tokenVisible = $state(false);
  let tokenError = $state("");
  let rotating = $state(false);

  const pendingCount = $derived(approvals.filter((item) => item.status === "pending").length);
  const mcpUrl = typeof location === "undefined" ? "/mcp" : location.origin + "/mcp";

  function openTokenCard() {
    go("overview");
    setTimeout(() => document.getElementById("api-token-card")?.scrollIntoView({ behavior: "smooth", block: "center" }), 50);
  }

  function go(next: Tab) {
    tab = next;
    history.replaceState(null, "", next === "overview" ? location.pathname : "#" + next);
    if (next === "approvals") void pollApprovals();
    window.scrollTo({ top: 0 });
  }

  async function pollApprovals() {
    try {
      approvals = await api.approvals();
      approvalsError = "";
    } catch (reason) {
      approvalsError = reason instanceof Error ? reason.message : "Gagal memuat approval.";
    } finally {
      approvalsLoading = false;
      now = Date.now();
    }
  }

  // Approvals are short-lived (10 min TTL); poll while the page is open,
  // faster when visible. Same data Console shows, decided from either side.
  onMount(() => {
    void pollApprovals();
    let timer: ReturnType<typeof setTimeout>;
    const loop = () => {
      timer = setTimeout(async () => {
        await pollApprovals();
        loop();
      }, document.visibilityState === "visible" ? 2_000 : 10_000);
    };
    loop();
    const onVisible = () => { if (document.visibilityState === "visible") void pollApprovals(); };
    const onHash = () => (tab = fromHash());
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener("hashchange", onHash);
    return () => {
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener("hashchange", onHash);
    };
  });

  $effect(() => {
    document.title = (pendingCount ? `(${pendingCount}) ` : "") + "Toolsmith";
  });

  async function decide(approval: AdminApproval, decision: "approve" | "deny") {
    try {
      await api.decide(approval.id, decision);
      ontoast(decision === "approve" ? `${approval.tool} disetujui.` : `${approval.tool} ditolak.`);
    } catch (reason) {
      approvalsError = reason instanceof Error ? reason.message : "Gagal menyimpan keputusan.";
    }
    await pollApprovals();
  }

  async function clearHistory() {
    try {
      approvals = await api.clearApprovals();
    } catch (reason) {
      approvalsError = reason instanceof Error ? reason.message : "Gagal membersihkan riwayat.";
    }
  }

  async function showToken() {
    tokenError = "";
    try {
      const response = await fetch("/admin/token", { cache: "no-store", credentials: "same-origin", headers: { accept: "application/json" } });
      const result = await response.json();
      if (!response.ok) throw new Error(result.error ?? "Gagal mengambil API token.");
      apiToken = result.token;
      api.setToken(result.token);
      tokenVisible = true;
    } catch (reason) {
      tokenError = reason instanceof Error ? reason.message : "Terjadi kesalahan.";
    }
  }

  async function rotateToken() {
    rotating = true;
    tokenError = "";
    try {
      const response = await fetch("/admin/token", {
        method: "POST", credentials: "same-origin", cache: "no-store",
        headers: { "content-type": "application/x-www-form-urlencoded", accept: "application/json" },
        body: new URLSearchParams({ _csrf: csrfToken }),
      });
      const result = await response.json();
      if (!response.ok) throw new Error(result.error ?? "Gagal membuat token baru.");
      apiToken = result.token;
      api.setToken(result.token);
      tokenVisible = true;
      ontoast("API token baru dibuat. Perbarui token di Console dan extension.");
    } catch (reason) {
      tokenError = reason instanceof Error ? reason.message : "Terjadi kesalahan.";
    } finally {
      rotating = false;
    }
  }

  async function copy(text: string, label: string) {
    try {
      if (navigator.clipboard?.writeText && window.isSecureContext) {
        await navigator.clipboard.writeText(text);
      } else {
        const textarea = document.createElement("textarea");
        textarea.value = text;
        textarea.setAttribute("readonly", "");
        textarea.style.cssText = "position:fixed;opacity:0;pointer-events:none";
        document.body.appendChild(textarea);
        textarea.select();
        const copied = document.execCommand("copy");
        textarea.remove();
        if (!copied) throw new Error("copy_failed");
      }
      ontoast(`${label} disalin.`);
    } catch {
      tokenError = "Gagal menyalin. Browser mungkin memblokir akses clipboard.";
    }
  }
</script>

<div class="min-h-screen bg-canvas text-fg md:grid md:grid-cols-[232px_minmax(0,1fr)]">
  <!-- Sidebar (desktop) -->
  <aside class="sticky top-0 hidden h-screen flex-col gap-4 border-r border-line bg-canvas px-2 py-3 md:flex">
    <div class="flex items-center gap-2.5 px-2 py-1">
      <BrandMark size={28} />
      <div class="leading-4"><div class="text-[13px] font-semibold">Toolsmith</div><div class="text-[11px] text-fg-faint">Server MCP</div></div>
    </div>
    <nav class="grid gap-px" aria-label="Administrasi">
      {#each tabs as item (item.id)}
        <button type="button" aria-current={tab === item.id ? "page" : undefined}
          class={["flex h-8 w-full items-center gap-2 rounded-md px-2 text-left text-[13px] transition-colors", tab === item.id ? "bg-surface-active font-medium text-fg" : "text-fg-subtle hover:bg-surface-hover hover:text-fg"]}
          onclick={() => go(item.id)}>
          <Icon name={item.icon} size={15} />
          <span class="flex-1">{item.label}</span>
          {#if item.id === "approvals" && pendingCount}<span class="grid h-[18px] min-w-[18px] place-items-center rounded-full bg-warning px-1 text-[11px] font-semibold text-black">{pendingCount}</span>{/if}
        </button>
      {/each}
    </nav>
    <div class="mt-auto border-t border-line pt-2">
      <UserMenu {username} {busy} {onlogout} ontoken={openTokenCard} />
    </div>
  </aside>

  <!-- Top bar (mobile) -->
  <header class="sticky top-0 z-20 flex h-14 items-center gap-2.5 border-b border-line bg-canvas/95 px-4 pr-16 backdrop-blur md:hidden">
    <BrandMark size={26} />
    <span class="text-sm font-semibold">{current.label}</span>
    <div class="ml-auto"><UserMenu {username} {busy} {onlogout} ontoken={openTokenCard} compact /></div>
  </header>

  <main class="min-w-0 bg-surface pb-24 md:pb-10">
    <div class="mx-auto max-w-[920px] px-4 pt-5 sm:px-6 md:pt-7 md:pr-20">
      <div class="mb-5 hidden md:block">
        <h1 class="text-xl font-semibold tracking-tight">{current.label}</h1>
        <p class="mt-0.5 max-w-[65ch] text-sm text-fg-subtle">{current.description}</p>
      </div>
      <p class="mb-4 text-sm text-fg-subtle md:hidden">{current.description}</p>

      {#if tab === "overview"}
        <div class="grid gap-3 sm:grid-cols-2">
          <button type="button" class="group rounded-xl border border-line bg-surface-raised p-4 text-left transition-colors hover:border-line-strong" onclick={() => go("approvals")}>
            <div class="flex items-center justify-between"><span class="text-sm font-medium">Approval menunggu</span><Icon name="shield" class="text-fg-faint group-hover:text-fg-subtle" /></div>
            {#if approvalsLoading}<div class="mt-3 h-8 w-14 animate-pulse rounded bg-surface-active"></div>{:else}<p class={["mt-2 text-3xl font-semibold tabular-nums", pendingCount ? "text-warning" : ""]}>{pendingCount}</p>{/if}
            <p class="mt-1 text-xs text-fg-subtle">{pendingCount ? "Ketuk untuk memutuskan." : "Tidak ada yang menunggu."}</p>
          </button>
          <div class="rounded-xl border border-line bg-surface-raised p-4">
            <div class="flex items-center justify-between"><span class="text-sm font-medium">Endpoint MCP</span><Icon name="plug" class="text-fg-faint" /></div>
            <p class="mt-1 text-xs text-fg-subtle">Alamat untuk client MCP dan Toolsmith extension.</p>
            <div class="mt-3 flex items-center gap-2"><code class="min-w-0 flex-1 truncate rounded-md border border-line bg-canvas px-2.5 py-1.5 font-mono text-xs text-fg-muted">{mcpUrl}</code><button type="button" aria-label="Salin endpoint" title="Salin" class="grid h-8 w-8 shrink-0 place-items-center rounded-md border border-line text-fg-muted hover:bg-surface-hover hover:text-fg" onclick={() => copy(mcpUrl, "Endpoint")}><Icon name="copy" size={14} /></button></div>
          </div>
          <div class="grid grid-cols-2 gap-3 sm:col-span-2">
            <button type="button" class="flex items-center gap-3 rounded-xl border border-line bg-surface-raised p-4 text-left transition-colors hover:border-line-strong" onclick={() => go("tools")}><span class="grid h-9 w-9 place-items-center rounded-lg bg-accent/12 text-accent-link"><Icon name="wrench" /></span><span><span class="block text-sm font-medium">Izin tool</span><span class="block text-xs text-fg-subtle">Atur per tool atau per kategori</span></span></button>
            <button type="button" class="flex items-center gap-3 rounded-xl border border-line bg-surface-raised p-4 text-left transition-colors hover:border-line-strong" onclick={() => go("credentials")}><span class="grid h-9 w-9 place-items-center rounded-lg bg-accent/12 text-accent-link"><Icon name="key" /></span><span><span class="block text-sm font-medium">Akun browser</span><span class="block text-xs text-fg-subtle">Login tanpa AI melihat password</span></span></button>
          </div>
          <section id="api-token-card" class="rounded-xl border border-line bg-surface-raised p-4 sm:col-span-2">
            <div class="flex flex-wrap items-center justify-between gap-3">
              <div><h2 class="text-sm font-medium">API token</h2><p class="mt-0.5 text-xs text-fg-subtle">Token autentikasi untuk koneksi MCP dan Toolsmith Console.</p></div>
              {#if !tokenVisible}<button type="button" class="inline-flex h-8 items-center gap-1.5 rounded-md border border-line px-3 text-xs font-medium text-fg-muted hover:bg-surface-hover hover:text-fg" onclick={showToken}><Icon name="eye" size={14} />Tampilkan</button>{/if}
            </div>
            {#if tokenVisible}
              <div class="mt-3 break-all rounded-md border border-line bg-canvas p-3 font-mono text-xs text-fg-muted">{apiToken}</div>
              <div class="mt-3 flex flex-wrap gap-2">
                <button type="button" class="inline-flex h-8 items-center gap-1.5 rounded-md border border-line px-3 text-xs font-medium hover:bg-surface-hover" onclick={() => copy(apiToken, "API token")}><Icon name="copy" size={14} />Salin</button>
                <button type="button" disabled={rotating} class="h-8 rounded-md border border-line px-3 text-xs font-medium hover:bg-surface-hover disabled:opacity-50" onclick={rotateToken}>{rotating ? "Membuat…" : "Generate baru"}</button>
                <button type="button" class="inline-flex h-8 items-center gap-1.5 rounded-md px-3 text-xs font-medium text-fg-subtle hover:bg-surface-hover hover:text-fg" onclick={() => (tokenVisible = false)}><Icon name="eyeOff" size={14} />Sembunyikan</button>
              </div>
            {/if}
            {#if tokenError}<p class="mt-3 rounded-md border border-danger/20 bg-danger/5 px-3 py-2 text-sm text-danger" role="alert">{tokenError}</p>{/if}
          </section>
        </div>
      {:else if tab === "projects"}
        <ProjectsPanel {api} {ontoast} />
      {:else if tab === "skills"}
        <SkillsPanel {api} {ontoast} />
      {:else if tab === "tools"}
        <ToolsPanel {api} {ontoast} />
      {:else if tab === "approvals"}
        <ApprovalsPanel {approvals} loading={approvalsLoading} error={approvalsError} {now} ondecide={decide} onclear={clearHistory} />
      {:else}
        <CredentialsPanel {api} {ontoast} />
      {/if}
    </div>
  </main>

  <!-- Bottom tab bar (mobile) -->
  <nav class="fixed inset-x-0 bottom-0 z-20 grid grid-cols-6 border-t border-line bg-canvas/95 pb-[env(safe-area-inset-bottom)] backdrop-blur md:hidden" aria-label="Administrasi">
    {#each tabs as item (item.id)}
      <button type="button" aria-current={tab === item.id ? "page" : undefined}
        class={["relative flex h-14 flex-col items-center justify-center gap-1 text-[11px] transition-colors", tab === item.id ? "font-medium text-fg" : "text-fg-subtle"]}
        onclick={() => go(item.id)}>
        <span class="relative"><Icon name={item.icon} size={19} />
          {#if item.id === "approvals" && pendingCount}<span class="absolute -right-2.5 -top-1.5 grid h-4 min-w-4 place-items-center rounded-full bg-warning px-1 text-[10px] font-semibold text-black">{pendingCount}</span>{/if}
        </span>
        {item.short}
        {#if tab === item.id}<span class="absolute top-0 h-0.5 w-8 rounded-full bg-accent"></span>{/if}
      </button>
    {/each}
  </nav>
</div>
