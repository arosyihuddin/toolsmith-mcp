<script lang="ts">
  const ALWAYS_ASK_TITLE = "Tool ini selalu meminta persetujuan karena mengirim file dari komputer ke situs web. Hanya Blokir yang bisa dipilih selain itu.";
  import { onMount } from "svelte";
  import Icon from "./Icon.svelte";
  import OptionDropdown from "./OptionDropdown.svelte";
  import {
    categoryDescriptions, categoryLabels, permissionLabels, sectionLabels,
    type AdminApi, type AdminTool, type PermissionMode, type PermissionSection,
  } from "./api";

  interface Props { api: AdminApi; ontoast: (message: string) => void }
  let { api, ontoast }: Props = $props();

  let tools = $state<AdminTool[]>([]);
  let loading = $state(true);
  let error = $state("");
  let search = $state("");
  let filter = $state<"all" | "always_allow" | "require_approval" | "blocked" | "hidden">("all");
  let busy = $state<Set<string>>(new Set());
  let collapsed = $state<Set<string>>(new Set());
  let pending = $state<
    | { kind: "section"; section: PermissionSection; permission: PermissionMode }
    | { kind: "category"; category: string; names: string[]; permission: Exclude<PermissionMode, "custom"> | null }
    | null
  >(null);
  let confirmDialog = $state<HTMLDialogElement>();

  const sections: PermissionSection[] = ["read_only", "edit_delete", "other"];
  const choices: Exclude<PermissionMode, "custom">[] = ["always_allow", "require_approval", "blocked"];
  const shortLabel: Record<string, string> = { always_allow: "Izinkan", require_approval: "Tanya", blocked: "Blokir" };
  // Same icon set and colours as Toolsmith Console's tool rows.
  const permIcon: Record<string, { icon: string; label: string; on: string; hover: string }> = {
    always_allow: { icon: "shieldCheck", label: "Selalu izinkan", on: "text-success", hover: "hover:text-fg" },
    require_approval: { icon: "shieldAlert", label: "Perlu persetujuan", on: "text-warning", hover: "hover:text-fg" },
    blocked: { icon: "ban", label: "Blokir", on: "text-danger", hover: "hover:text-danger" },
    custom: { icon: "sliders", label: "Aturan kustom (diatur dari Console)", on: "text-accent-link", hover: "" },
  };
  type BulkChoice = "always_allow" | "require_approval" | "blocked" | "default" | "mixed";
  const bulkOptions: { value: BulkChoice; label: string; description: string; icon: string; tone: string }[] = [
    { value: "always_allow", label: "Semua diizinkan", description: "Semua tool di kategori ini jalan tanpa bertanya.", icon: "shieldCheck", tone: "text-success" },
    { value: "require_approval", label: "Semua perlu persetujuan", description: "Setiap pemanggilan menunggu persetujuanmu.", icon: "shieldAlert", tone: "text-warning" },
    { value: "blocked", label: "Semua diblokir", description: "Tool di kategori ini tidak bisa dipakai.", icon: "ban", tone: "text-danger" },
    { value: "default", label: "Ikuti bawaan", description: "Hapus pengaturan khusus; tiap tool kembali ke izin bawaannya.", icon: "rotateCcw", tone: "text-fg-subtle" },
  ];
  const mixedOption = { value: "mixed" as BulkChoice, label: "Campuran", description: "Tool di kategori ini punya izin berbeda-beda.", icon: "layers", tone: "text-fg-subtle" };
  let details = $state<Set<string>>(new Set());
  function toggleDetail(name: string) {
    const next = new Set(details);
    if (next.has(name)) next.delete(name); else next.add(name);
    details = next;
  }

  async function load() {
    error = "";
    try {
      tools = await api.tools();
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal memuat tool.";
    } finally {
      loading = false;
    }
  }
  onMount(() => { void load(); });

  const counts = $derived({
    all: tools.length,
    always_allow: tools.filter((tool) => tool.permission === "always_allow").length,
    require_approval: tools.filter((tool) => tool.permission === "require_approval" || tool.permission === "custom").length,
    blocked: tools.filter((tool) => tool.permission === "blocked").length,
    hidden: tools.filter((tool) => !tool.exposed).length,
  });

  const sectionPermission = (section: PermissionSection): PermissionMode =>
    tools.find((tool) => tool.section === section)?.sectionPermission ?? (section === "read_only" ? "always_allow" : "require_approval");

  const filtered = $derived.by(() => {
    const query = search.trim().toLowerCase();
    return tools.filter((tool) => {
      if (query && !`${tool.name} ${tool.description} ${tool.group}`.toLowerCase().includes(query)) return false;
      if (filter === "hidden") return !tool.exposed;
      if (filter === "require_approval") return tool.permission === "require_approval" || tool.permission === "custom";
      if (filter !== "all") return tool.permission === filter;
      return true;
    });
  });
  const categoryKey = (tool: AdminTool) => (categoryLabels[tool.category] ? tool.category : "other");
  const groups = $derived.by(() => {
    const map = new Map<string, AdminTool[]>();
    for (const tool of filtered) {
      const key = categoryKey(tool);
      if (!map.has(key)) map.set(key, []);
      map.get(key)!.push(tool);
    }
    const order = [...Object.keys(categoryLabels), "other"];
    return [...map.entries()].sort((a, b) => order.indexOf(a[0]) - order.indexOf(b[0]));
  });
  const allInCategory = (category: string) => tools.filter((tool) => categoryKey(tool) === category);

  function categoryState(items: AdminTool[]): BulkChoice {
    if (items.every((tool) => tool.permissionOverride === null)) return "default";
    const first = items[0]?.permissionOverride;
    return first && first !== "custom" && items.every((tool) => tool.permissionOverride === first) ? first : "mixed";
  }

  function markBusy(keys: string[], on: boolean) {
    const next = new Set(busy);
    for (const key of keys) {
      if (on) next.add(key); else next.delete(key);
    }
    busy = next;
  }
  function replace(tool: AdminTool) {
    tools = tools.map((item) => (item.name === tool.name ? tool : item));
  }

  async function setPermission(tool: AdminTool, permission: PermissionMode | null) {
    if ((tool.permissionOverride ?? null) === permission) return;
    markBusy([tool.name], true);
    try {
      replace((await api.setToolPermission(tool.name, permission)).tool);
      ontoast(permission ? `${tool.name}: ${permissionLabels[permission]}` : `${tool.name} mengikuti bawaan`);
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal menyimpan izin.";
    } finally {
      markBusy([tool.name], false);
    }
  }

  async function setExposed(tool: AdminTool) {
    markBusy([tool.name], true);
    try {
      replace((await api.setToolExposed(tool.name, !tool.exposed)).tool);
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal menyimpan exposure.";
    } finally {
      markBusy([tool.name], false);
    }
  }

  function askSection(section: PermissionSection, permission: PermissionMode) {
    if (sectionPermission(section) === permission) return;
    pending = { kind: "section", section, permission };
    confirmDialog?.showModal();
  }

  function askCategory(category: string, value: BulkChoice) {
    if (value === "mixed") return;
    const names = allInCategory(category).map((tool) => tool.name);
    pending = { kind: "category", category, names, permission: value === "default" ? null : (value as Exclude<PermissionMode, "custom">) };
    confirmDialog?.showModal();
  }

  async function apply() {
    const target = pending;
    confirmDialog?.close();
    if (!target) return;
    if (target.kind === "section") {
      markBusy(["section:" + target.section], true);
      try {
        tools = (await api.setSectionPermission(target.section, target.permission)).tools;
        ontoast(`${sectionLabels[target.section].label}: ${permissionLabels[target.permission]}`);
      } catch (reason) {
        error = reason instanceof Error ? reason.message : "Gagal menyimpan kebijakan bagian.";
      } finally {
        markBusy(["section:" + target.section], false);
      }
      return;
    }
    markBusy(target.names, true);
    try {
      tools = await api.setBulkPermission(target.names, target.permission);
      ontoast(`${categoryLabels[target.category] ?? "Lainnya"}: ${target.permission ? permissionLabels[target.permission] : "ikuti bawaan"}`);
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal mengubah kategori.";
    } finally {
      markBusy(target.names, false);
    }
  }

  function toggle(category: string) {
    const next = new Set(collapsed);
    if (next.has(category)) next.delete(category); else next.add(category);
    collapsed = next;
  }

  const filterChips = [
    { id: "all", label: "Semua" },
    { id: "always_allow", label: "Diizinkan" },
    { id: "require_approval", label: "Perlu persetujuan" },
    { id: "blocked", label: "Diblokir" },
    { id: "hidden", label: "Disembunyikan" },
  ] as const;
</script>

<div class="space-y-4">
  <!-- Search + summary filters -->
  <div class="space-y-3">
    <label class="flex h-10 items-center gap-2 rounded-lg border border-line-field bg-field px-3 transition focus-within:border-accent/60 focus-within:ring-1 focus-within:ring-accent-link/40">
      <Icon name="search" size={15} class="text-fg-faint" />
      <input bind:value={search} type="search" placeholder="Cari nama atau deskripsi tool…" aria-label="Cari tool" class="h-full min-w-0 flex-1 bg-transparent text-sm outline-none placeholder:text-fg-faint" />
    </label>
    <div class="-mx-4 flex gap-1.5 overflow-x-auto px-4 pb-1 sm:mx-0 sm:flex-wrap sm:px-0" role="group" aria-label="Filter izin">
      {#each filterChips as chip (chip.id)}
        <button type="button" aria-pressed={filter === chip.id}
          class={["inline-flex h-8 shrink-0 items-center gap-1.5 rounded-full border px-3 text-xs font-medium transition-colors", filter === chip.id ? "border-accent/50 bg-accent/12 text-fg" : "border-line text-fg-subtle hover:bg-surface-hover hover:text-fg"]}
          onclick={() => (filter = chip.id)}>
          {chip.label}
          {#if loading}<span class="h-3 w-4 animate-pulse rounded bg-surface-active"></span>{:else}<span class="tabular-nums text-fg-faint">{counts[chip.id]}</span>{/if}
        </button>
      {/each}
    </div>
  </div>

  {#if error}<p class="rounded-lg border border-danger/20 bg-danger/5 px-3 py-2 text-sm text-danger" role="alert">{error}</p>{/if}

  {#if loading}
    <div class="space-y-3" aria-busy="true" aria-label="Memuat tool">
      {#each Array(3) as _, group (group)}
        <div class="overflow-hidden rounded-xl border border-line bg-surface-raised">
          <div class="flex items-center gap-3 border-b border-line px-4 py-3"><div class="h-3.5 w-40 animate-pulse rounded bg-surface-active"></div><div class="ml-auto h-7 w-32 animate-pulse rounded-md bg-surface-active"></div></div>
          {#each Array(3) as __, index (index)}
            <div class="flex flex-wrap items-center gap-3 px-4 py-3"><div class="min-w-[12rem] flex-1 space-y-2"><div class={["h-3 animate-pulse rounded bg-surface-active", ["w-28", "w-40", "w-24"][index % 3]]}></div><div class="h-2.5 w-2/3 animate-pulse rounded bg-surface-active"></div></div><div class="h-8 w-56 animate-pulse rounded-md bg-surface-active"></div></div>
          {/each}
        </div>
      {/each}
    </div>
  {:else if !groups.length}
    <div class="rounded-xl border border-line bg-surface-raised px-4 py-12 text-center">
      <p class="text-sm font-medium">{search || filter !== "all" ? "Tidak ada tool yang cocok" : "Server belum menyediakan tool"}</p>
      {#if search || filter !== "all"}<button type="button" class="mt-3 h-8 rounded-md border border-line px-3 text-xs font-medium text-fg-muted hover:bg-surface-hover hover:text-fg" onclick={() => { search = ""; filter = "all"; }}>Hapus filter</button>{/if}
    </div>
  {:else}
    <div class="space-y-3">
    {#each groups as [category, items] (category)}
      {@const every = allInCategory(category)}
      {@const catState = categoryState(every)}
      {@const open = !collapsed.has(category)}
      <section class="overflow-hidden rounded-lg border border-line/70 bg-surface-raised">
        <div class="flex items-center gap-3 bg-surface-hover/50 px-3 py-3 sm:px-4">
          <button type="button" class={["flex min-w-0 flex-1 items-center gap-3 text-left", open ? "text-fg" : "text-fg-subtle"]} aria-expanded={open} onclick={() => toggle(category)}>
            <span class="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg bg-surface-active/70 text-fg-subtle"><Icon name="folder" /></span>
            <span class="min-w-0 flex-1">
              <span class="flex flex-wrap items-center gap-2">
                <span class="text-sm font-medium text-fg">{categoryLabels[category] ?? "Lainnya"}</span>
                <span class="inline-flex min-w-6 items-center justify-center rounded-full bg-surface-active/70 px-2 py-0.5 text-xs tabular-nums text-fg-muted">{items.length}{items.length !== every.length ? "/" + every.length : ""}</span>
              </span>
              <span class="mt-0.5 hidden truncate text-xs text-fg-subtle sm:block">{categoryDescriptions[category] ?? categoryDescriptions.other}</span>
            </span>
          </button>
          <OptionDropdown label={"Izin semua tool " + (categoryLabels[category] ?? "Lainnya")} value={catState}
            options={catState === "mixed" ? [mixedOption, ...bulkOptions] : bulkOptions}
            disabled={every.some((tool) => busy.has(tool.name))}
            onchange={(value) => askCategory(category, value)} />
          <button type="button" class="rounded-md p-1 text-fg-faint transition-colors hover:bg-surface-hover hover:text-fg" aria-label={(open ? "Ciutkan " : "Buka ") + (categoryLabels[category] ?? "Lainnya")} aria-expanded={open} onclick={() => toggle(category)}>
            <Icon name="chevron" class={["transition-transform duration-200", open && "rotate-180"]} />
          </button>
        </div>
        {#if open}
          <div class="border-t border-line/50 px-1 pb-2 pt-1 sm:px-2">
            {#each items as tool (tool.name)}
              {@const activePermission = tool.alwaysAsk && tool.permission !== "blocked" ? "require_approval" : (tool.permissionOverride ?? tool.permission)}
              {@const inherited = tool.permissionOverride === null}
              <div class={["rounded-md transition-colors hover:bg-surface-hover/60", !tool.exposed && "opacity-60"]}>
                <div class="flex min-h-12 items-center gap-2 px-2 py-2 sm:gap-3 sm:px-3">
                  <div class="min-w-0 flex-1">
                    <div class="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                      <span class="truncate font-mono text-sm text-fg" title={tool.name}>{tool.name}</span>
                      <span class={["inline-flex shrink-0 items-center rounded px-1.5 py-0.5 text-[10px] font-medium leading-none", tool.section === "read_only" ? "bg-success/10 text-success" : tool.section === "edit_delete" ? "bg-warning/10 text-warning" : "bg-surface-hover text-fg-muted"]}>{tool.section === "read_only" ? "Read-only" : tool.section === "edit_delete" ? "Edit/Delete" : "Other"}</span>
                      {#if tool.alwaysAsk}<span class="inline-flex shrink-0 items-center rounded bg-warning/10 px-1.5 py-0.5 text-[10px] font-medium leading-none text-warning" title={ALWAYS_ASK_TITLE}>Selalu minta persetujuan</span>
                      {:else if tool.defaultPermission && inherited}<span class="inline-flex shrink-0 items-center rounded bg-accent/10 px-1.5 py-0.5 text-[10px] font-medium leading-none text-accent-link" title="Izin bawaan tool ini, berlaku selama tidak ada pengaturan khusus. Kebijakan bagian tidak menimpanya.">Bawaan</span>{/if}
                    </div>
                  </div>
                  {#if !inherited}
                    <button type="button" class="hidden h-7 w-7 shrink-0 items-center justify-center rounded-md text-fg-faint transition-colors hover:bg-surface-hover hover:text-fg disabled:opacity-40 sm:flex" title="Ikuti bawaan" aria-label={"Kembalikan " + tool.name + " ke izin bawaan"} disabled={busy.has(tool.name)} onclick={() => setPermission(tool, null)}><Icon name="rotateCcw" size={14} /></button>
                  {/if}
                  <div class="flex shrink-0 items-center gap-0.5 rounded-lg bg-surface-hover/70 p-0.5" role="group" aria-label={"Izin " + tool.name}>
                    {#each choices as choice (choice)}
                      <button type="button" aria-pressed={activePermission === choice} disabled={busy.has(tool.name) || (tool.alwaysAsk && choice === "always_allow")}
                        title={tool.alwaysAsk && choice === "always_allow" ? ALWAYS_ASK_TITLE : permIcon[choice].label + (inherited && activePermission === choice ? " (bawaan)" : "")} aria-label={permIcon[choice].label + " " + tool.name}
                        class={["flex h-8 w-8 items-center justify-center rounded-md transition-colors disabled:opacity-40 sm:h-7 sm:w-7", activePermission === choice ? "bg-surface-raised shadow-sm " + permIcon[choice].on : "text-fg-faint hover:bg-surface-hover " + permIcon[choice].hover]}
                        onclick={() => setPermission(tool, activePermission === choice && !inherited ? null : choice)}><Icon name={permIcon[choice].icon} size={15} /></button>
                    {/each}
                    {#if activePermission === "custom"}
                      <span class={["flex h-8 w-8 items-center justify-center rounded-md bg-surface-raised shadow-sm sm:h-7 sm:w-7", permIcon.custom.on]} title={permIcon.custom.label} aria-label={permIcon.custom.label}><Icon name="sliders" size={15} /></span>
                    {/if}
                  </div>
                  <div class="flex w-9 shrink-0 justify-center">
                    <button type="button" role="switch" aria-checked={tool.exposed} aria-label={(tool.exposed ? "Sembunyikan " : "Tampilkan ") + tool.name}
                      title={tool.exposed ? "Ditawarkan ke client MCP" : "Disembunyikan dari client MCP"} disabled={busy.has(tool.name)}
                      class={["relative inline-flex h-5 w-9 shrink-0 items-center rounded-full transition-colors disabled:opacity-50", tool.exposed ? "bg-accent" : "bg-line-strong"]}
                      onclick={() => setExposed(tool)}>
                      <span class={["inline-block h-4 w-4 rounded-full bg-white shadow-sm transition-transform", tool.exposed ? "translate-x-[18px]" : "translate-x-0.5"]}></span>
                    </button>
                  </div>
                  <button type="button" class={["hidden h-7 w-7 shrink-0 items-center justify-center rounded-md transition-colors hover:bg-surface-hover hover:text-fg sm:flex", details.has(tool.name) ? "text-fg" : "text-fg-faint opacity-70 hover:opacity-100"]} aria-label={"Detail " + tool.name} aria-expanded={details.has(tool.name)} title="Detail tool" onclick={() => toggleDetail(tool.name)}><Icon name="info" size={15} /></button>
                </div>
                {#if details.has(tool.name)}
                  <div class="space-y-1 px-3 pb-3 text-xs text-fg-subtle sm:px-4">
                    <p class="leading-5">{tool.description}</p>
                    <p class="text-fg-faint">Risiko <span class="font-medium text-fg-muted">{tool.risk}</span> · {inherited ? (tool.defaultPermission ? "mengikuti izin bawaan tool" : "mengikuti kebijakan " + sectionLabels[tool.section].label) : "pengaturan khusus"}: <span class="font-medium text-fg-muted">{permissionLabels[tool.permission]}</span></p>
                  </div>
                {/if}
              </div>
            {/each}
          </div>
        {/if}
      </section>
    {/each}
    </div>
  {/if}

  <!-- Advanced: section policies -->
  <details class="group rounded-xl border border-line bg-surface-raised">
    <summary class="flex cursor-pointer list-none items-center gap-2 px-4 py-3 text-sm font-medium [&::-webkit-details-marker]:hidden">
      <Icon name="sliders" size={15} class="text-fg-faint" />
      Kebijakan per kelompok risiko
      <span class="ml-1 hidden text-xs font-normal text-fg-subtle sm:inline">untuk tool tanpa pengaturan khusus atau izin bawaan</span>
      <Icon name="chevron" size={15} class="ml-auto text-fg-faint transition-transform group-open:rotate-180" />
    </summary>
    <div class="divide-y divide-line border-t border-line">
      {#each sections as section (section)}
        {@const current = sectionPermission(section)}
        <div class="flex flex-wrap items-center gap-x-4 gap-y-2 px-4 py-3">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium">{sectionLabels[section].label} <span class="ml-1 text-xs font-normal text-fg-faint">{tools.filter((tool) => tool.section === section).length} tool</span></div>
            <p class="text-xs text-fg-subtle">{sectionLabels[section].description}</p>
          </div>
          <div class="inline-flex items-center gap-0.5 rounded-lg bg-surface-hover/70 p-0.5" role="group" aria-label={"Kebijakan " + sectionLabels[section].label}>
            {#each choices as choice (choice)}
              <button type="button" aria-pressed={current === choice} disabled={busy.has("section:" + section) || loading}
                title={permIcon[choice].label} aria-label={permIcon[choice].label + " untuk " + sectionLabels[section].label}
                class={["flex h-8 items-center gap-1.5 rounded-md px-2 text-xs font-medium transition-colors disabled:opacity-40 sm:h-7", current === choice ? "bg-surface-raised shadow-sm " + permIcon[choice].on : "text-fg-faint hover:bg-surface-hover " + permIcon[choice].hover]}
                onclick={() => askSection(section, choice)}><Icon name={permIcon[choice].icon} size={14} /><span class="hidden sm:inline">{shortLabel[choice]}</span></button>
            {/each}
          </div>
        </div>
      {/each}
    </div>
  </details>
</div>

<dialog bind:this={confirmDialog} class="m-auto w-[min(420px,calc(100%-2rem))] rounded-xl border border-line-strong bg-surface-raised p-0 text-fg shadow-2xl backdrop:bg-black/50"
  onclose={() => (pending = null)} onclick={(event) => { if (event.target === confirmDialog) confirmDialog?.close(); }}>
  {#if pending}
    <div class="p-4">
      {#if pending.kind === "section"}
        <h3 class="text-sm font-semibold">Ubah kebijakan {sectionLabels[pending.section].label}?</h3>
        <p class="mt-1.5 text-sm text-fg-subtle">Tool di kelompok ini memakai <span class="font-medium text-fg">{permissionLabels[pending.permission]}</span>, dan pengaturan khusus per tool di kelompok ini dihapus. Izin bawaan tool tetap berlaku.</p>
      {:else}
        <h3 class="text-sm font-semibold">Ubah semua tool {categoryLabels[pending.category] ?? "Lainnya"}?</h3>
        <p class="mt-1.5 text-sm text-fg-subtle">{pending.names.length} tool akan {pending.permission ? "diubah menjadi" : "kembali ke"} <span class="font-medium text-fg">{pending.permission ? permissionLabels[pending.permission] : "izin bawaannya"}</span>. Pengaturan khusus tiap tool di kategori ini diganti.</p>
      {/if}
    </div>
    <div class="flex justify-end gap-2 border-t border-line px-4 py-2.5">
      <button type="button" class="h-9 rounded-md border border-line px-3 text-sm text-fg-muted hover:bg-surface-hover hover:text-fg sm:h-8" onclick={() => confirmDialog?.close()}>Batal</button>
      <button type="button" class={["h-9 rounded-md px-3 text-sm font-medium sm:h-8", pending.permission === "blocked" ? "bg-danger text-white hover:bg-danger/90" : "bg-accent text-accent-fg hover:bg-accent-hover"]} onclick={apply}>Ubah</button>
    </div>
  {/if}
</dialog>
