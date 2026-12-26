<script lang="ts">
  import { onMount } from "svelte";
  import Icon from "./Icon.svelte";
  import { timeAgo, type AdminApi, type AdminProject, type AdminProjectDetail, type AdminProjectSkill } from "./api";

  interface Props { api: AdminApi; ontoast: (message: string) => void }
  let { api, ontoast }: Props = $props();

  let projects = $state<AdminProject[]>([]);
  let loading = $state(true);
  let error = $state("");
  let selected = $state<string | null>(null);
  let detail = $state<AdminProjectDetail | null>(null);
  let draft = $state("");
  let saving = $state(false);
  let now = $state(Date.now());
  let skills = $state<AdminProjectSkill[]>([]);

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
    try {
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
    Agent membaca konteks ini lewat <code class="font-mono">project_context</code> dan meninggalkan catatan lewat <code class="font-mono">project_handoff</code>.
    Pengelolaan lengkap (todo, aktivitas, AGENTS.md) ada di Toolsmith Console.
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
                    {#if project.openTodos}<span class="rounded bg-accent/10 px-1.5 py-0.5 text-[10px] font-medium text-accent">{project.openTodos} todo</span>{/if}</span>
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
          <h2 class="text-sm font-medium">{detail.project.name}</h2>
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
                  {#if note.pinned}<span class="rounded bg-accent/10 px-1.5 py-0.5 text-[10px] text-accent">Disematkan</span>{/if}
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
          <header class="border-b border-line px-4 py-3"><h2 class="text-sm font-medium">Todo proyek</h2></header>
          <ul class="divide-y divide-line">
            {#each detail.todos as todo (todo.id)}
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
