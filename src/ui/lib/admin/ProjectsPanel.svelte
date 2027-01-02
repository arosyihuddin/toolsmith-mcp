<script lang="ts">
  import { onMount } from "svelte";
  import Icon from "./Icon.svelte";
  import {
    timeAgo, type AdminApi, type AdminBrainMemory, type AdminBrainStatus, type AdminMemoryKind,
    type AdminProject, type AdminProjectDetail, type AdminProjectSkill,
  } from "./api";

  interface Props { api: AdminApi; ontoast: (message: string) => void }
  let { api, ontoast }: Props = $props();

  let projects = $state<AdminProject[]>([]);
  let loading = $state(true);
  let error = $state("");
  let selected = $state<string | null>(null);
  let detail = $state<AdminProjectDetail | null>(null);
  let draft = $state("");
  let saving = $state(false);
  // Finished todos pile up; show what is still open unless asked otherwise.
  let todoFilter = $state<"open" | "completed" | "all">("open");
  const todoCounts = $derived({ open: detail?.todos.filter((t) => t.status !== "completed").length ?? 0, completed: detail?.todos.filter((t) => t.status === "completed").length ?? 0, all: detail?.todos.length ?? 0 });
  const shownTodos = $derived((detail?.todos ?? []).filter((t) => todoFilter === "all" || (todoFilter === "completed" ? t.status === "completed" : t.status !== "completed")));
  let now = $state(Date.now());
  let skills = $state<AdminProjectSkill[]>([]);

  // Brain: decisions and knowledge agents keep through project_memory.
  let memory = $state<AdminBrainMemory[]>([]);
  let memoryQuery = $state("");
  let memoryLoading = $state(false);
  let brainAvailable = $state(true);
  let newKind = $state<AdminMemoryKind>("decision");
  let newText = $state("");
  let editing = $state<string | null>(null);
  let editText = $state("");
  let memoryBusy = $state(false);
  let sync = $state<AdminBrainStatus | null>(null);
  const kindLabel: Record<AdminMemoryKind, string> = { decision: "Keputusan", knowledge: "Pengetahuan" };
  const syncState: Record<string, string> = { ready: "Tersinkron", pending: "Menunggu kirim", offline: "Offline", disconnecting: "Memutus" };

  async function loadMemory(id: string, query = memoryQuery) {
    memoryLoading = true;
    try {
      memory = (await api.projectMemory(id, query.trim())).items;
      brainAvailable = true;
    } catch (reason) {
      brainAvailable = false;
      error = reason instanceof Error ? reason.message : "Gagal memuat memori.";
    } finally {
      memoryLoading = false;
    }
  }

  async function loadSync(id: string) {
    try { sync = await api.projectSync(id); } catch { sync = null; }
  }

  // Search waits for a short pause in typing.
  $effect(() => {
    const id = detail?.project.id;
    const query = memoryQuery;
    if (!id) return;
    const timer = setTimeout(() => void loadMemory(id, query), 250);
    return () => clearTimeout(timer);
  });

  async function saveMemory(input: { kind: AdminMemoryKind; id?: string; revision?: string; text: string | null }, done: string) {
    if (!detail) return;
    memoryBusy = true;
    try {
      await api.saveProjectMemory(detail.project.id, input);
      ontoast(done);
      editing = null;
      await loadMemory(detail.project.id);
      void loadSync(detail.project.id);
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal menyimpan memori.";
    } finally {
      memoryBusy = false;
    }
  }

  async function addMemory() {
    const text = newText.trim();
    if (!text) return;
    await saveMemory({ kind: newKind, text }, "Memori ditambahkan.");
    newText = "";
  }

  function removeMemory(item: AdminBrainMemory) {
    if (!confirm("Hapus memori ini?")) return;
    void saveMemory({ kind: item.kind, id: item.id, revision: item.revision, text: null }, "Memori dihapus.");
  }

  async function setSkill(name: string, enabled: boolean | null) {
    if (!detail) return;
    try {
      const { skill } = await api.setProjectSkill(detail.project.id, name, enabled);
      skills = skills.map((s) => (s.name === name ? skill : s));
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal mengubah skill.";
    }
  }

  const dirty = $derived(Boolean(detail && draft !== detail.project.summary));

  async function load() {
    error = "";
    try {
      projects = (await api.projects()).projects;
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal memuat proyek.";
    } finally {
      loading = false;
    }
  }

  async function open(id: string) {
    selected = id;
    detail = null;
    memory = [];
    brainAvailable = true;
    memoryQuery = "";
    editing = null;
    sync = null;
    try {
      void loadSync(id);
      detail = await api.project(id);
      draft = detail.project.summary;
      skills = (await api.projectSkills(id)).skills;
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal memuat proyek.";
    }
  }

  async function save() {
    if (!detail) return;
    saving = true;
    try {
      await api.updateProjectSummary(detail.project.id, draft);
      ontoast("Ringkasan disimpan.");
      await open(detail.project.id);
      await load();
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal menyimpan ringkasan.";
    } finally {
      saving = false;
    }
  }

  onMount(() => {
    void load();
    const timer = setInterval(() => { now = Date.now(); }, 30_000);
    return () => clearInterval(timer);
  });

  const statusDot: Record<string, string> = { pending: "bg-fg-faint", in_progress: "bg-warning", completed: "bg-success" };
</script>

<div class="space-y-4">
  <p class="rounded-lg border border-line bg-surface-raised px-3 py-2 text-xs text-fg-subtle">
    Agent membaca konteks ini lewat <code class="font-mono">project_context</code> dan meninggalkan catatan lewat <code class="font-mono">project_handoff</code>; keputusan dan pengetahuan lewat <code class="font-mono">project_memory</code>.
    Ringkasan dan memori bisa diubah di sini; pengelolaan lengkap (todo, pengaturan sinkronisasi antar runtime, konflik, aktivitas, AGENTS.md) ada di Toolsmith Console.
  </p>
  {#if error}<p class="rounded-lg border border-danger/20 bg-danger/5 px-3 py-2 text-sm text-danger" role="alert">{error}</p>{/if}

  {#if !selected}
    <section class="overflow-hidden rounded-xl border border-line bg-surface-raised">
      {#if loading}
        <div class="divide-y divide-line" aria-busy="true" aria-label="Memuat proyek">
          {#each Array(3) as _, index (index)}<div class="flex items-center gap-3 px-4 py-3.5"><div class="h-9 w-9 animate-pulse rounded-lg bg-surface-active"></div><div class="flex-1 space-y-2"><div class="h-3 w-40 animate-pulse rounded bg-surface-active"></div><div class="h-2.5 w-2/3 animate-pulse rounded bg-surface-active"></div></div></div>{/each}
        </div>
      {:else if !projects.length}
        <div class="flex flex-col items-center px-4 py-12 text-center">
          <span class="grid h-11 w-11 place-items-center rounded-xl border border-line bg-surface-hover text-fg-subtle"><Icon name="folder" size={20} /></span>
          <p class="mt-3 text-sm font-medium">Belum ada proyek</p>
          <p class="mt-1 max-w-sm text-xs text-fg-subtle">Proyek terdaftar otomatis saat agent pertama kali memanggil project_context.</p>
        </div>
      {:else}
        <ul class="divide-y divide-line">
          {#each projects as project (project.id)}
            <li>
              <button type="button" class="flex w-full items-start gap-3 px-4 py-3 text-left transition-colors hover:bg-surface-hover/50" onclick={() => open(project.id)}>
                <span class="grid h-9 w-9 shrink-0 place-items-center rounded-lg border border-line bg-surface-hover text-fg-subtle"><Icon name="folder" /></span>
                <span class="min-w-0 flex-1">
                  <span class="flex flex-wrap items-center gap-2"><span class="text-sm font-medium">{project.name}</span>
                    {#if project.openTodos}<span class="rounded bg-accent/10 px-1.5 py-0.5 text-[10px] font-medium text-accent-link">{project.openTodos} todo</span>{/if}</span>
                  <span class="block truncate font-mono text-[11px] text-fg-faint">{project.root}</span>
                  {#if project.lastAgent}<span class="mt-0.5 block text-xs text-fg-subtle">{project.lastAgent} · {project.lastActiveAt ? timeAgo(project.lastActiveAt, now) : ""}</span>{/if}
                </span>
                <Icon name="chevron" size={15} class="mt-2 -rotate-90 text-fg-faint" />
              </button>
            </li>
          {/each}
        </ul>
      {/if}
    </section>
  {:else}
    <button type="button" class="inline-flex h-8 items-center gap-1.5 rounded-md px-2 text-sm text-fg-subtle hover:bg-surface-hover hover:text-fg" onclick={() => { selected = null; detail = null; }}>
      <Icon name="chevron" size={15} class="rotate-90" /> Semua proyek
    </button>
    {#if !detail}
      <div class="h-40 animate-pulse rounded-xl border border-line bg-surface-raised" aria-busy="true" aria-label="Memuat proyek"></div>
    {:else}
      <section class="overflow-hidden rounded-xl border border-line bg-surface-raised">
        <header class="border-b border-line px-4 py-3">
          <div class="flex flex-wrap items-center gap-2">
            <h2 class="text-sm font-medium">{detail.project.name}</h2>
            {#if sync && sync.mode !== "local"}
              <span class={["rounded px-1.5 py-0.5 text-[10px] font-medium", sync.state === "ready" ? "bg-success/10 text-success" : sync.state === "offline" ? "bg-danger/10 text-danger" : "bg-warning/10 text-warning"]}>
                {sync.mode === "hub" ? "Hub" : "Replika"} · {syncState[sync.state] ?? sync.state}
              </span>
            {/if}
          </div>
          <p class="truncate font-mono text-[11px] text-fg-faint">{detail.project.root}</p>
        </header>
        <div class="space-y-2 p-4">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h3 class="text-xs font-medium text-fg-muted">Ringkasan</h3>
            {#if detail.project.summaryUpdatedBy}<span class="text-xs text-fg-faint">{detail.project.summaryUpdatedBy} · {detail.project.summaryUpdatedAt ? timeAgo(detail.project.summaryUpdatedAt, now) : ""}</span>{/if}
          </div>
          <textarea bind:value={draft} rows="8" spellcheck="false" aria-label="Ringkasan proyek" placeholder="Tujuan, stack, struktur, konvensi, perintah build/test, status…"
            class="w-full resize-y rounded-lg border border-line-field bg-field px-3 py-2 font-mono text-[13px] leading-6 outline-none placeholder:text-fg-faint focus-visible:border-accent/60"></textarea>
          <div class="flex items-center gap-2">
            <button type="button" disabled={!dirty || saving} class="h-9 rounded-md bg-accent px-3 text-sm font-medium text-accent-fg hover:bg-accent-hover disabled:opacity-50 sm:h-8" onclick={save}>{saving ? "Menyimpan…" : "Simpan"}</button>
            {#if dirty}<span class="text-xs text-warning">Belum disimpan</span>{/if}
          </div>
        </div>
      </section>

      {#if brainAvailable}
        <section class="overflow-hidden rounded-xl border border-line bg-surface-raised">
          <header class="flex flex-wrap items-center justify-between gap-2 border-b border-line px-4 py-3">
            <div>
              <h2 class="text-sm font-medium">Memori</h2>
              <p class="mt-0.5 text-xs text-fg-subtle">Keputusan dan pengetahuan yang dibaca agent lewat project_memory.</p>
            </div>
            <label class="relative w-full sm:w-56">
              <span class="sr-only">Cari memori</span>
              <Icon name="search" size={14} class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-fg-faint" />
              <input bind:value={memoryQuery} type="search" placeholder="Cari memori…" class="h-9 w-full rounded-md border border-line-field bg-field pl-8 pr-2 text-sm outline-none placeholder:text-fg-faint focus-visible:border-accent/60 sm:h-8" />
            </label>
          </header>
          <form class="flex flex-col gap-2 border-b border-line p-4 sm:flex-row sm:items-start" onsubmit={(event) => { event.preventDefault(); void addMemory(); }}>
            <div class="inline-flex shrink-0 items-center gap-0.5 self-start rounded-lg border border-line bg-surface p-0.5 dark:border-transparent dark:bg-canvas" role="group" aria-label="Jenis memori">
              {#each ["decision", "knowledge"] as const as kind (kind)}
                <button type="button" aria-pressed={newKind === kind} onclick={() => (newKind = kind)}
                  class={["h-8 rounded px-2.5 text-xs font-medium transition-colors sm:h-7", newKind === kind ? "bg-surface-active text-fg" : "text-fg-subtle hover:text-fg"]}>{kindLabel[kind]}</button>
              {/each}
            </div>
            <textarea bind:value={newText} rows="2" aria-label="Isi memori baru" placeholder={newKind === "decision" ? "Contoh: Pakai Bun, bukan Node, untuk semua script." : "Contoh: Tes e2e butuh port 3100 kosong."}
              class="min-h-9 flex-1 resize-y rounded-lg border border-line-field bg-field px-3 py-2 text-sm outline-none placeholder:text-fg-faint focus-visible:border-accent/60"
              onkeydown={(event) => { if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) { event.preventDefault(); void addMemory(); } }}></textarea>
            <button type="submit" disabled={!newText.trim() || memoryBusy} class="inline-flex h-9 shrink-0 items-center justify-center gap-1.5 rounded-md bg-accent px-3 text-sm font-medium text-accent-fg hover:bg-accent-hover disabled:opacity-50 sm:h-8">
              <Icon name="plus" size={14} /> Tambah
            </button>
          </form>
          {#if memoryLoading && !memory.length}
            <div class="space-y-2 p-4" aria-busy="true" aria-label="Memuat memori">{#each Array(2) as _, i (i)}<div class="h-3 w-2/3 animate-pulse rounded bg-surface-active"></div>{/each}</div>
          {:else if !memory.length}
            <p class="px-4 py-6 text-center text-sm text-fg-subtle">{memoryQuery.trim() ? "Tidak ada memori yang cocok." : "Belum ada memori. Agent menambahkannya lewat project_memory, atau tambahkan di atas."}</p>
          {:else}
            <ul class={["divide-y divide-line transition-opacity", memoryLoading && "opacity-60"]}>
              {#each memory as item (item.id)}
                <li class="group px-4 py-3">
                  <div class="flex flex-wrap items-center gap-2 text-xs">
                    <span class={["rounded px-1.5 py-0.5 text-[10px] font-medium", item.kind === "decision" ? "bg-accent/10 text-accent-link" : "bg-info/10 text-info"]}>{kindLabel[item.kind]}</span>
                    <span class="text-fg-subtle">{item.author}</span>
                    <span class="text-fg-faint">{timeAgo(item.updated, now)}</span>
                    {#if editing !== item.id}
                      <span class="ml-auto flex gap-0.5 sm:opacity-0 sm:transition-opacity sm:group-hover:opacity-100 sm:group-focus-within:opacity-100">
                        <button type="button" aria-label="Ubah memori" class="grid h-7 w-7 place-items-center rounded text-fg-subtle hover:bg-surface-hover hover:text-fg" onclick={() => { editing = item.id; editText = item.content; }}><Icon name="pencil" size={13} /></button>
                        <button type="button" aria-label="Hapus memori" class="grid h-7 w-7 place-items-center rounded text-fg-subtle hover:bg-danger/10 hover:text-danger" onclick={() => removeMemory(item)}><Icon name="trash" size={13} /></button>
                      </span>
                    {/if}
                  </div>
                  {#if editing === item.id}
                    <textarea bind:value={editText} rows="3" aria-label="Ubah isi memori" class="mt-2 w-full resize-y rounded-lg border border-line-field bg-field px-3 py-2 text-sm outline-none focus-visible:border-accent/60"></textarea>
                    <div class="mt-2 flex gap-2">
                      <button type="button" disabled={!editText.trim() || editText.trim() === item.content || memoryBusy} class="h-8 rounded-md bg-accent px-3 text-xs font-medium text-accent-fg hover:bg-accent-hover disabled:opacity-50"
                        onclick={() => saveMemory({ kind: item.kind, id: item.id, revision: item.revision, text: editText.trim() }, "Memori disimpan.")}>Simpan</button>
                      <button type="button" class="h-8 rounded-md px-3 text-xs text-fg-subtle hover:bg-surface-hover hover:text-fg" onclick={() => (editing = null)}>Batal</button>
                    </div>
                  {:else}
                    <p class="mt-1 whitespace-pre-wrap text-sm text-fg-muted">{item.content}</p>
                  {/if}
                </li>
              {/each}
            </ul>
          {/if}
        </section>

        {#if sync}
          <section class="overflow-hidden rounded-xl border border-line bg-surface-raised">
            <header class="border-b border-line px-4 py-3">
              <h2 class="text-sm font-medium">Sinkronisasi</h2>
              <p class="mt-0.5 text-xs text-fg-subtle">Berbagi proyek ini dengan runtime lain (satu hub, banyak replika). Atur hub, undangan, dan konflik di Toolsmith Console.</p>
            </header>
            {#if sync.mode === "local"}
              <p class="px-4 py-4 text-sm text-fg-subtle">Proyek ini hanya ada di runtime ini.</p>
            {:else}
              <dl class="grid grid-cols-[7rem_1fr] gap-x-3 gap-y-1.5 px-4 py-3 text-xs">
                <dt class="text-fg-faint">Peran</dt><dd class="text-fg-muted">{sync.mode === "hub" ? "Hub (sumber utama)" : "Replika"}</dd>
                <dt class="text-fg-faint">Status</dt><dd class="text-fg-muted">{syncState[sync.state] ?? sync.state}</dd>
                {#if sync.endpoint}<dt class="text-fg-faint">Hub</dt><dd class="break-all font-mono text-fg-muted">{sync.endpoint}</dd>{/if}
                <dt class="text-fg-faint">Terakhir sinkron</dt><dd class="text-fg-muted">{sync.synced ? timeAgo(sync.synced, now) : "Belum pernah"}</dd>
                <dt class="text-fg-faint">Dibagikan</dt><dd class="text-fg-muted">{sync.categories.join(", ") || "—"}</dd>
              </dl>
            {/if}
            {#if sync.pending || sync.conflicts}
              <p class="border-t border-line bg-warning/5 px-4 py-2.5 text-xs text-warning">
                {#if sync.pending}{sync.pending} perubahan menunggu dikirim.{/if}
                {#if sync.conflicts} {sync.conflicts} konflik perlu diselesaikan di Console.{/if}
              </p>
            {/if}
          </section>
        {/if}
      {/if}

      <section class="overflow-hidden rounded-xl border border-line bg-surface-raised">
        <header class="border-b border-line px-4 py-3"><h2 class="text-sm font-medium">Serah terima terakhir</h2></header>
        {#if !detail.notes.length}
          <p class="px-4 py-6 text-center text-sm text-fg-subtle">Belum ada catatan serah terima.</p>
        {:else}
          <ul class="divide-y divide-line">
            {#each detail.notes.slice(0, 5) as note (note.id)}
              <li class="px-4 py-3">
                <div class="flex flex-wrap items-center gap-2 text-xs">
                  <span class="font-medium text-fg">{note.agent}</span>
                  {#if note.kind === "auto"}<span class="rounded bg-surface-active px-1.5 py-0.5 text-[10px] text-fg-subtle">Otomatis</span>{/if}
                  {#if note.pinned}<span class="rounded bg-accent/10 px-1.5 py-0.5 text-[10px] text-accent-link">Disematkan</span>{/if}
                  <span class="text-fg-faint">{timeAgo(note.createdAt, now)}</span>
                </div>
                <p class="mt-1 whitespace-pre-wrap text-sm text-fg-muted">{note.summary}</p>
                {#if note.next.length}<ul class="mt-1 list-disc pl-5 text-xs text-fg-subtle">{#each note.next as item, i (i)}<li>{item}</li>{/each}</ul>{/if}
              </li>
            {/each}
          </ul>
        {/if}
      </section>

      {#if skills.length}
        <section class="overflow-hidden rounded-xl border border-line bg-surface-raised">
          <header class="border-b border-line px-4 py-3"><h2 class="text-sm font-medium">Skill</h2><p class="mt-0.5 text-xs text-fg-subtle">Yang aktif bisa dimuat agent lewat skill_load. Pustaka skill dikelola di Console.</p></header>
          <ul class="divide-y divide-line">
            {#each skills as skill (skill.name)}
              <li class="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-2.5">
                <span class={["h-2 w-2 shrink-0 rounded-full", skill.enabled ? "bg-success" : "bg-fg-faint"]}></span>
                <span class="min-w-0 flex-1"><span class="block font-mono text-sm">{skill.name}</span><span class="line-clamp-1 text-xs text-fg-subtle">{skill.description}</span></span>
                <div class="inline-flex items-center gap-0.5 rounded-lg border border-line bg-surface p-0.5 dark:border-transparent dark:bg-canvas" role="group" aria-label={"Skill " + skill.name}>
                  {#each [[null, "Bawaan"], [true, "Aktif"], [false, "Nonaktif"]] as [value, label] (label)}
                    <button type="button" aria-pressed={skill.override === value}
                      class={["h-8 rounded px-2.5 text-xs font-medium transition-colors sm:h-7", skill.override === value ? "bg-surface-active text-fg" : "text-fg-subtle hover:text-fg"]}
                      onclick={() => setSkill(skill.name, value as boolean | null)}>{label}</button>
                  {/each}
                </div>
              </li>
            {/each}
          </ul>
        </section>
      {/if}

      {#if detail.todos.length}
        <section class="overflow-hidden rounded-xl border border-line bg-surface-raised">
          <header class="flex flex-wrap items-center justify-between gap-2 border-b border-line px-4 py-3">
            <h2 class="text-sm font-medium">Todo proyek</h2>
            <div class="flex gap-1 rounded-lg bg-surface p-0.5" role="group" aria-label="Filter status todo">
              {#each [{ value: "open", label: "Belum selesai" }, { value: "completed", label: "Selesai" }, { value: "all", label: "Semua" }] as option (option.value)}
                <button type="button" aria-pressed={todoFilter === option.value} class={["rounded-md px-2.5 py-1 text-xs", todoFilter === option.value ? "bg-surface-raised font-medium text-fg shadow-sm" : "text-fg-subtle hover:text-fg"]} onclick={() => (todoFilter = option.value as typeof todoFilter)}>{option.label} ({todoCounts[option.value as keyof typeof todoCounts]})</button>
              {/each}
            </div>
          </header>
          {#if !shownTodos.length}<p class="px-4 py-5 text-center text-sm text-fg-subtle">{todoFilter === "open" ? "Semua todo sudah selesai." : "Belum ada todo yang selesai."}</p>{/if}
          <ul class="divide-y divide-line">
            {#each shownTodos as todo (todo.id)}
              <li class="flex items-center gap-2.5 px-4 py-2.5 text-sm">
                <span class={["h-2 w-2 shrink-0 rounded-full", statusDot[todo.status]]}></span>
                <span class={todo.status === "completed" ? "text-fg-faint line-through" : ""}>{todo.title}</span>
              </li>
            {/each}
          </ul>
        </section>
      {/if}
    {/if}
  {/if}
</div>
