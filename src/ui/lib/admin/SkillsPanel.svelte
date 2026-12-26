<script lang="ts">
  import { onMount } from "svelte";
  import Icon from "./Icon.svelte";
  import { timeAgo, type AdminApi, type AdminDiscoveredSkill, type AdminSkill, type AdminSkillDetail, type AdminSkillFileContent } from "./api";

  interface Props { api: AdminApi; ontoast: (message: string) => void }
  let { api, ontoast }: Props = $props();

  let skills = $state<AdminSkill[]>([]);
  let root = $state("");
  let loading = $state(true);
  let error = $state("");
  let search = $state("");

  let selected = $state<string | null>(null);
  let detail = $state<AdminSkillDetail | null>(null);
  let draft = $state("");
  let saving = $state(false);
  let fileView = $state<AdminSkillFileContent | null>(null);
  let confirmDelete = $state(false);
  const dirty = $derived(Boolean(detail && draft !== detail.content));

  // Add skill: find on this computer, upload a .skill/.zip, or write a new one.
  let adding = $state(false);
  let addTab = $state<"discover" | "upload" | "create">("discover");
  let discovered = $state<AdminDiscoveredSkill[] | null>(null);
  let discovering = $state(false);
  let extraRoot = $state("");
  let picked = $state<Set<string>>(new Set());
  let overwrite = $state(false);
  let addBusy = $state(false);
  let addError = $state("");
  let uploadFile = $state<File | null>(null);
  let createForm = $state({ name: "", description: "", body: "" });

  const now = Date.now();
  const visible = $derived.by(() => {
    const q = search.trim().toLowerCase();
    return q ? skills.filter((s) => (s.name + " " + s.description).toLowerCase().includes(q)) : skills;
  });
  const sourceLabel = (source: string) =>
    source.startsWith("import:") ? "Impor dari " + source.slice(7) : source.startsWith("upload:") ? "Unggahan " + source.slice(7) : source === "created" ? "Dibuat di Toolsmith" : source;
  const size = (bytes: number) => (bytes < 1024 ? bytes + " B" : bytes < 1048576 ? (bytes / 1024).toFixed(1) + " KB" : (bytes / 1048576).toFixed(1) + " MB");

  async function load() {
    error = "";
    try {
      const result = await api.skills();
      skills = result.skills;
      root = result.root;
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal memuat skill.";
    } finally {
      loading = false;
    }
  }

  async function open(name: string) {
    selected = name;
    detail = null;
    fileView = null;
    confirmDelete = false;
    try {
      detail = (await api.skill(name)).skill;
      draft = detail.content;
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal memuat skill.";
    }
  }

  async function save() {
    if (!detail || !dirty) return;
    saving = true;
    try {
      detail = (await api.updateSkill(detail.name, { content: draft })).skill;
      draft = detail.content;
      ontoast("SKILL.md disimpan.");
      await load();
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal menyimpan SKILL.md.";
    } finally {
      saving = false;
    }
  }

  async function setDefault(skill: AdminSkill, enabled: boolean) {
    try {
      const { skill: updated } = await api.updateSkill(skill.name, { enabledByDefault: enabled });
      skills = skills.map((s) => (s.name === skill.name ? { ...s, enabledByDefault: updated.enabledByDefault } : s));
      if (detail?.name === skill.name) detail = { ...detail, enabledByDefault: updated.enabledByDefault };
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal mengubah skill.";
    }
  }

  async function remove() {
    if (!detail) return;
    try {
      await api.deleteSkill(detail.name);
      ontoast(`Skill ${detail.name} dihapus.`);
      selected = null;
      detail = null;
      await load();
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal menghapus skill.";
    }
  }

  async function viewFile(path: string) {
    if (!detail) return;
    if (path === "SKILL.md") { fileView = null; return; }
    try { fileView = (await api.skillFile(detail.name, path)).file; }
    catch (reason) { error = reason instanceof Error ? reason.message : "Gagal membuka file."; }
  }

  function openAdd() {
    adding = true;
    addError = "";
    picked = new Set();
    overwrite = false;
    uploadFile = null;
    createForm = { name: "", description: "", body: "" };
    if (!discovered) void discover();
  }

  async function discover() {
    discovering = true;
    addError = "";
    try { discovered = (await api.discoverSkills(extraRoot.trim() ? [extraRoot.trim()] : [])).skills; }
    catch (reason) { addError = reason instanceof Error ? reason.message : "Gagal mencari skill."; }
    finally { discovering = false; }
  }

  function toggle(path: string) {
    const next = new Set(picked);
    if (next.has(path)) next.delete(path); else next.add(path);
    picked = next;
  }

  async function submitAdd() {
    addBusy = true;
    addError = "";
    try {
      if (addTab === "discover") {
        const { results } = await api.importSkills([...picked], overwrite);
        const ok = results.filter((r) => r.ok);
        const failed = results.filter((r) => !r.ok);
        if (failed.length) addError = failed.map((r) => `${r.path}: ${r.error}`).join("\n");
        if (ok.length) ontoast(`${ok.length} skill diimpor.`);
        if (!failed.length) adding = false;
        discovered = null;
      } else if (addTab === "upload") {
        if (!uploadFile) throw new Error("Pilih file .skill atau .zip.");
        const buffer = new Uint8Array(await uploadFile.arrayBuffer());
        let binary = "";
        for (let i = 0; i < buffer.length; i += 0x8000) binary += String.fromCharCode(...buffer.subarray(i, i + 0x8000));
        const { skill } = await api.uploadSkill(uploadFile.name, btoa(binary), overwrite);
        ontoast(`Skill ${skill.name} dipasang.`);
        adding = false;
      } else {
        const { skill } = await api.createSkill(createForm);
        ontoast(`Skill ${skill.name} dibuat.`);
        adding = false;
        await load();
        await open(skill.name);
        return;
      }
      await load();
    } catch (reason) {
      addError = reason instanceof Error ? reason.message : "Gagal menambah skill.";
    } finally {
      addBusy = false;
    }
  }

  const canSubmit = $derived(
    addTab === "discover" ? picked.size > 0 : addTab === "upload" ? Boolean(uploadFile) : Boolean(createForm.name.trim() && createForm.description.trim()),
  );

  onMount(() => { void load(); });
</script>

<div class="space-y-4">
  <p class="rounded-lg border border-line bg-surface-raised px-3 py-2 text-xs text-fg-subtle">
    Skill dipasang sekali di sini dan dipakai semua agent lewat <code class="font-mono">skill_list</code> dan <code class="font-mono">skill_load</code>. Toolsmith tidak pernah menjalankan skrip skill.
    {#if root}<span class="mt-1 block truncate font-mono text-[11px] text-fg-faint" title={root}>{root}</span>{/if}
  </p>
  {#if error}<p class="rounded-lg border border-danger/20 bg-danger/5 px-3 py-2 text-sm text-danger" role="alert">{error}</p>{/if}

  <!-- The content column is narrow, so the library and a skill's detail take turns at full width. -->
  <div>
    <!-- Library -->
    <section class={["overflow-hidden rounded-xl border border-line bg-surface-raised", selected && "hidden"]}>
      <header class="flex items-center gap-2 border-b border-line px-3 py-2.5">
        <label class="flex h-8 min-w-0 flex-1 items-center gap-2 rounded-lg border border-line-field bg-field px-2.5 focus-within:border-accent/60">
          <Icon name="search" size={14} class="text-fg-faint" />
          <input bind:value={search} placeholder="Cari skill…" aria-label="Cari skill" class="min-w-0 flex-1 bg-transparent text-sm outline-none placeholder:text-fg-faint" />
        </label>
        <button type="button" class="inline-flex h-8 items-center gap-1.5 rounded-lg bg-accent px-3 text-sm font-medium text-accent-fg transition-colors hover:bg-accent-hover" onclick={openAdd}><Icon name="plus" size={14} /> Tambah</button>
      </header>
      {#if loading}
        <div class="divide-y divide-line" aria-busy="true" aria-label="Memuat skill">
          {#each Array(3) as _, index (index)}<div class="space-y-2 px-4 py-3.5"><div class="h-3 w-32 animate-pulse rounded bg-surface-active"></div><div class="h-2.5 w-3/4 animate-pulse rounded bg-surface-active"></div></div>{/each}
        </div>
      {:else if !skills.length}
        <div class="flex flex-col items-center px-4 py-12 text-center">
          <span class="grid h-11 w-11 place-items-center rounded-xl bg-field text-fg-subtle"><Icon name="sparkles" size={20} /></span>
          <p class="mt-3 text-sm font-medium">Belum ada skill</p>
          <p class="mt-1 max-w-xs text-xs text-fg-subtle">Impor skill yang sudah ada di komputer ini (Claude, Codex, dan lainnya), unggah file .skill, atau buat baru.</p>
          <button type="button" class="mt-4 inline-flex h-8 items-center gap-1.5 rounded-lg bg-button px-3 text-sm font-medium ring-1 ring-line hover:bg-surface-hover dark:ring-transparent" onclick={openAdd}><Icon name="plus" size={14} /> Tambah skill</button>
        </div>
      {:else if !visible.length}
        <p class="px-4 py-8 text-center text-sm text-fg-subtle">Tidak ada skill yang cocok.</p>
      {:else}
        <ul class="max-h-[70vh] divide-y divide-line overflow-y-auto">
          {#each visible as skill (skill.name)}
            <li>
              <button type="button" class={["w-full px-4 py-3 text-left transition-colors hover:bg-surface-hover", selected === skill.name && "bg-surface-hover"]} onclick={() => void open(skill.name)}>
                <span class="flex items-center gap-2">
                  <span class="truncate font-mono text-[13px] text-fg">{skill.name}</span>
                  {#if skill.hasScripts}<span class="rounded-md bg-warning/10 px-1.5 text-[11px] font-medium text-warning">Skrip</span>{/if}
                  {#if !skill.enabledByDefault}<span class="rounded-md bg-surface-active px-1.5 text-[11px] text-fg-subtle">Nonaktif</span>{/if}
                </span>
                <span class="mt-1 line-clamp-2 text-xs leading-5 text-fg-subtle">{skill.description}</span>
              </button>
            </li>
          {/each}
        </ul>
      {/if}
    </section>

    <!-- Detail -->
    <section class={["min-w-0 overflow-hidden rounded-xl border border-line bg-surface-raised", !selected && "hidden"]}>
      {#if !selected}
        <span></span>
      {:else if !detail}
        <div class="space-y-3 p-4" aria-busy="true"><div class="h-4 w-40 animate-pulse rounded bg-surface-active"></div><div class="h-48 animate-pulse rounded-lg bg-surface-active"></div></div>
      {:else}
        <header class="flex flex-wrap items-center gap-2 border-b border-line px-3 py-2.5 sm:px-4">
          <button type="button" class="grid h-8 w-8 place-items-center rounded-lg text-fg-subtle hover:bg-surface-hover" aria-label="Kembali ke daftar" onclick={() => { selected = null; detail = null; }}><Icon name="back" /></button>
          <div class="min-w-0 flex-1">
            <p class="truncate font-mono text-sm font-medium text-fg">{detail.name}</p>
            <p class="truncate text-xs text-fg-subtle">{sourceLabel(detail.source)} · diperbarui {timeAgo(detail.updatedAt, now)}</p>
          </div>
          {#if dirty}<span class="hidden text-xs text-warning sm:inline">Belum disimpan</span>{/if}
          <button type="button" class="h-8 rounded-lg bg-accent px-3 text-sm font-medium text-accent-fg transition-colors hover:bg-accent-hover disabled:opacity-50" disabled={!dirty || saving || Boolean(fileView)} onclick={() => void save()}>{saving ? "Menyimpan…" : "Simpan"}</button>
          {#if confirmDelete}
            <button type="button" class="h-8 rounded-lg bg-danger px-3 text-sm font-medium text-white hover:opacity-90" onclick={() => void remove()}>Hapus skill</button>
            <button type="button" class="h-8 rounded-lg px-2.5 text-sm text-fg-subtle hover:bg-surface-hover" onclick={() => (confirmDelete = false)}>Batal</button>
          {:else}
            <button type="button" class="grid h-8 w-8 place-items-center rounded-lg text-fg-subtle hover:bg-danger/10 hover:text-danger" aria-label="Hapus skill" title="Hapus skill" onclick={() => (confirmDelete = true)}><Icon name="trash" /></button>
          {/if}
        </header>
        <div class="flex items-center justify-between gap-3 border-b border-line px-4 py-3">
          <div>
            <p class="text-sm font-medium">Aktif secara bawaan</p>
            <p class="text-xs text-fg-subtle">Berlaku untuk semua proyek, kecuali yang diatur sendiri di panel Proyek.</p>
          </div>
          <button type="button" role="switch" aria-checked={detail.enabledByDefault} aria-label="Aktif secara bawaan" onclick={() => detail && void setDefault(detail, !detail.enabledByDefault)}
            class={["relative inline-flex h-5 w-9 shrink-0 items-center rounded-full transition-colors", detail.enabledByDefault ? "bg-accent" : "bg-line-strong"]}>
            <span class={["inline-block h-4 w-4 rounded-full bg-white shadow-sm transition-transform", detail.enabledByDefault ? "translate-x-[18px]" : "translate-x-[2px]"]}></span>
          </button>
        </div>
        {#if detail.hasScripts}
          <p class="border-b border-line bg-warning/5 px-4 py-2 text-xs text-warning">Skill ini berisi skrip. Toolsmith tidak menjalankannya; agent hanya bisa menjalankannya lewat bash, yang tetap mengikuti izin tool.</p>
        {/if}
        <div>
          <div class="flex gap-1 overflow-x-auto border-b border-line px-3 py-2" role="tablist" aria-label="File skill">
            {#each detail.files as file (file.path)}
              <button type="button" role="tab" aria-selected={fileView ? fileView.path === file.path : file.path === "SKILL.md"}
                class={["inline-flex shrink-0 items-center gap-1.5 rounded-lg px-2.5 py-1 text-xs transition-colors", (fileView ? fileView.path === file.path : file.path === "SKILL.md") ? "bg-surface-active text-fg" : "text-fg-subtle hover:bg-surface-hover hover:text-fg"]}
                title={file.path + " · " + size(file.size)} onclick={() => void viewFile(file.path)}>
                <Icon name="file" size={12} class={file.script ? "text-warning" : ""} />
                <span class="max-w-[16rem] truncate font-mono">{file.path}</span>
              </button>
            {/each}
          </div>
          <div class="min-w-0 p-3 sm:p-4">
            {#if fileView}
              <p class="mb-2 text-xs text-fg-subtle"><span class="font-mono text-fg">{fileView.path}</span> · {size(fileView.size)}{fileView.truncated ? " · dipotong" : ""}</p>
              {#if fileView.binary}<p class="text-sm text-fg-subtle">File biner, tidak ditampilkan.</p>
              {:else}<pre class="max-h-[55vh] overflow-auto whitespace-pre-wrap rounded-lg border border-line bg-surface p-3 font-mono text-[12px] leading-5 text-fg-muted">{fileView.text}</pre>{/if}
            {:else}
              <textarea bind:value={draft} spellcheck="false" aria-label="SKILL.md" rows="18"
                class="min-h-[420px] w-full resize-y rounded-lg border border-line-field bg-field px-3 py-2.5 font-mono text-[13px] leading-6 text-fg outline-none focus:border-accent/60"></textarea>
            {/if}
          </div>
        </div>
      {/if}
    </section>
  </div>
</div>

<svelte:window onkeydown={(e) => { if (adding && e.key === "Escape" && !addBusy) adding = false; }} />

{#if adding}
  <!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
  <div class="fixed inset-0 z-50 flex items-center justify-center bg-black/55 p-4" onclick={(e) => { if (e.target === e.currentTarget && !addBusy) adding = false; }}>
    <div class="ts-pop flex h-[min(82vh,640px)] w-full max-w-2xl flex-col overflow-hidden rounded-2xl border border-line bg-surface-raised" role="dialog" aria-modal="true" aria-label="Tambah skill">
      <header class="flex items-center justify-between border-b border-line px-5 py-3.5">
        <div><p class="text-[15px] font-semibold">Tambah skill</p><p class="text-xs text-fg-subtle">Skill disalin ke Toolsmith; folder aslinya tidak diubah.</p></div>
        <button type="button" class="grid h-8 w-8 place-items-center rounded-lg text-fg-subtle hover:bg-surface-hover" aria-label="Tutup" onclick={() => (adding = false)}><Icon name="x" /></button>
      </header>
      <div class="shrink-0 space-y-3 border-b border-line px-5 py-3">
        <div class="inline-flex gap-0.5 rounded-lg border border-line bg-surface p-0.5 dark:border-transparent dark:bg-canvas" role="group" aria-label="Cara menambah">
          {#each [["discover", "Temukan", "search"], ["upload", "Unggah .skill/.zip", "upload"], ["create", "Buat baru", "plus"]] as [id, label, icon] (id)}
            <button type="button" aria-pressed={addTab === id} onclick={() => { addTab = id as typeof addTab; addError = ""; }}
              class={["inline-flex h-7 items-center gap-1.5 rounded-md px-2.5 text-xs font-medium transition-colors", addTab === id ? "bg-surface-active text-fg shadow-sm" : "text-fg-subtle hover:text-fg"]}><Icon name={icon} size={13} />{label}</button>
          {/each}
        </div>
        {#if addTab === "discover"}
          <p class="text-xs text-fg-subtle">Dicari di ~/.claude/skills, ~/.codex/skills, ~/.agents/skills, ~/.config/opencode/skills, ~/.cursor/skills, dan folder skill di proyek.</p>
          <form class="flex gap-2" onsubmit={(e) => { e.preventDefault(); void discover(); }}>
            <input bind:value={extraRoot} placeholder="Folder lain (opsional), mis. /home/era/skills" class="h-8 min-w-0 flex-1 rounded-lg border border-line-field bg-field px-2.5 font-mono text-xs outline-none focus:border-accent/60" />
            <button type="submit" class="inline-flex h-8 items-center gap-1.5 rounded-lg bg-button px-3 text-xs font-medium ring-1 ring-line hover:bg-surface-hover dark:ring-transparent" disabled={discovering}><Icon name="refresh" size={13} />{discovering ? "Mencari…" : "Cari"}</button>
          </form>
        {/if}
      </div>
      <div class="min-h-0 flex-1 overflow-y-auto px-5 py-3">
        {#if addTab === "discover"}
          {#if discovering && !discovered}
            <p class="py-8 text-center text-sm text-fg-subtle">Mencari skill di komputer ini…</p>
          {:else if discovered && !discovered.length}
            <p class="py-8 text-center text-sm text-fg-subtle">Tidak ada skill ditemukan. Coba isi folder lain di atas.</p>
          {:else if discovered}
            <ul class="divide-y divide-line overflow-hidden rounded-xl border border-line">
              {#each discovered as item (item.path)}
                <li>
                  <label class={["flex items-start gap-3 px-3 py-2.5", item.error ? "opacity-60" : "cursor-pointer hover:bg-surface-hover"]}>
                    <input type="checkbox" class="mt-1 h-4 w-4 accent-[rgb(var(--c-accent))]" disabled={Boolean(item.error)} checked={picked.has(item.path)} onchange={() => toggle(item.path)} />
                    <span class="min-w-0 flex-1">
                      <span class="flex flex-wrap items-center gap-1.5"><span class="font-mono text-[13px]">{item.name}</span><span class="rounded-md bg-surface-active px-1.5 text-[11px] text-fg-subtle">{item.origin}</span>{#if item.imported}<span class="rounded-md bg-success/10 px-1.5 text-[11px] text-success">Sudah ada</span>{/if}</span>
                      <span class="mt-0.5 block line-clamp-2 text-xs text-fg-subtle">{item.error ?? item.description}</span>
                      <span class="block truncate font-mono text-[11px] text-fg-faint" title={item.path}>{item.path}</span>
                    </span>
                  </label>
                </li>
              {/each}
            </ul>
          {/if}
        {:else if addTab === "upload"}
          <label class="flex cursor-pointer flex-col items-center justify-center gap-2 rounded-xl border border-dashed border-line-strong px-4 py-12 text-center hover:bg-surface-hover">
            <Icon name="upload" size={22} class="text-fg-subtle" />
            <span class="text-sm font-medium">{uploadFile ? uploadFile.name : "Pilih file .skill atau .zip"}</span>
            <span class="text-xs text-fg-subtle">Berisi tepat satu SKILL.md, di akar atau di satu folder. Maks 20 MB.</span>
            <input type="file" accept=".skill,.zip,application/zip" class="sr-only" onchange={(e) => (uploadFile = e.currentTarget.files?.[0] ?? null)} />
          </label>
        {:else}
          <div class="space-y-3">
            <label class="block space-y-1.5 text-sm"><span class="font-medium text-fg-muted">Nama</span><input bind:value={createForm.name} placeholder="mis. review-kode" class="h-9 w-full rounded-lg border border-line-field bg-field px-3 font-mono text-sm outline-none focus:border-accent/60" /></label>
            <label class="block space-y-1.5 text-sm"><span class="font-medium text-fg-muted">Kapan dipakai</span><input bind:value={createForm.description} placeholder="Satu kalimat: kapan agent sebaiknya memakai skill ini" class="h-9 w-full rounded-lg border border-line-field bg-field px-3 text-sm outline-none focus:border-accent/60" /></label>
            <label class="block space-y-1.5 text-sm"><span class="font-medium text-fg-muted">Instruksi</span><textarea bind:value={createForm.body} rows="9" placeholder="Langkah-langkah untuk agent…" class="w-full resize-y rounded-lg border border-line-field bg-field px-3 py-2 font-mono text-[13px] leading-6 outline-none focus:border-accent/60"></textarea></label>
          </div>
        {/if}
      </div>
      <footer class="flex flex-wrap items-center gap-2 border-t border-line px-5 py-3">
        {#if addTab !== "create"}<label class="mr-auto flex items-center gap-2 text-xs text-fg-subtle"><input type="checkbox" bind:checked={overwrite} class="h-4 w-4 accent-[rgb(var(--c-accent))]" /> Timpa skill dengan nama yang sama</label>{:else}<span class="mr-auto"></span>{/if}
        {#if addError}<p class="order-first max-h-20 w-full overflow-auto whitespace-pre-wrap text-xs text-danger" role="alert">{addError}</p>{/if}
        <button type="button" class="h-8 rounded-lg px-3 text-sm text-fg-subtle hover:bg-surface-hover" disabled={addBusy} onclick={() => (adding = false)}>Batal</button>
        <button type="button" class="h-8 rounded-lg bg-accent px-3 text-sm font-medium text-accent-fg hover:bg-accent-hover disabled:opacity-50" disabled={!canSubmit || addBusy} onclick={() => void submitAdd()}>
          {addBusy ? "Memproses…" : addTab === "discover" ? `Impor${picked.size ? " " + picked.size : ""}` : addTab === "upload" ? "Pasang" : "Buat skill"}
        </button>
      </footer>
    </div>
  </div>
{/if}
