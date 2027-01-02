<script lang="ts">
  import { onMount } from "svelte";
  import Icon from "./Icon.svelte";
  import type { AdminApi, AdminCredential } from "./api";

  interface Props { api: AdminApi; ontoast: (message: string) => void }
  let { api, ontoast }: Props = $props();

  let items = $state<AdminCredential[]>([]);
  let loading = $state(true);
  let error = $state("");
  let encryptionConfigured = $state(true);

  let dialog = $state<HTMLDialogElement>();
  let editing = $state<AdminCredential | null>(null);
  let saving = $state(false);
  let formError = $state("");
  let showPassword = $state(false);
  let form = $state({ name: "", label: "", username: "", password: "", domainInput: "", domains: [] as string[], hideUsername: false });
  let deleteDialog = $state<HTMLDialogElement>();
  let deleteTarget = $state<AdminCredential | null>(null);

  async function load() {
    error = "";
    try {
      const response = await api.credentials();
      items = response.credentials;
      encryptionConfigured = response.encryptionConfigured;
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal memuat akun.";
    } finally {
      loading = false;
    }
  }
  onMount(() => { void load(); });

  const slug = (value: string) => value.toLowerCase().normalize("NFKD").replace(/[^a-z0-9._-]+/g, "-").replace(/^-+|-+$/g, "").slice(0, 64);
  const masked = (username: string) => {
    const at = username.indexOf("@");
    if (at > 0) return username[0] + "***" + username.slice(at);
    return username.length <= 2 ? "***" : username[0] + "***" + username[username.length - 1];
  };

  function open(item: AdminCredential | null) {
    editing = item;
    form = item
      ? { name: item.name, label: item.label, username: item.username, password: "", domainInput: "", domains: [...item.domains], hideUsername: item.hideUsername }
      : { name: "", label: "", username: "", password: "", domainInput: "", domains: [], hideUsername: false };
    formError = "";
    showPassword = false;
    dialog?.showModal();
  }

  function addDomain() {
    for (const part of form.domainInput.split(/[\s,]+/).map((value) => value.trim()).filter(Boolean)) {
      let host = part.toLowerCase();
      try { host = new URL(host.includes("://") ? host : "https://" + host).hostname; } catch { /* server validates */ }
      host = host.replace(/^www\./, "");
      if (host && !form.domains.includes(host)) form.domains = [...form.domains, host];
    }
    form.domainInput = "";
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (form.domainInput.trim()) addDomain();
    formError = "";
    if (!form.domains.length) { formError = "Isi minimal satu domain tempat akun ini boleh dipakai."; return; }
    if (!editing && !form.password) { formError = "Password wajib diisi."; return; }
    const payload = {
      name: form.name || slug(form.label),
      label: form.label,
      username: form.username,
      domains: form.domains,
      hideUsername: form.hideUsername,
      ...(form.password ? { password: form.password } : {}),
    };
    saving = true;
    try {
      if (editing) {
        const updated = await api.updateCredential(editing.id, payload);
        items = items.map((item) => (item.id === updated.id ? updated : item));
        ontoast("Akun diperbarui.");
      } else {
        const created = await api.createCredential(payload);
        items = [...items, created].sort((a, b) => a.name.localeCompare(b.name));
        ontoast("Akun disimpan.");
      }
      form.password = "";
      dialog?.close();
    } catch (reason) {
      formError = reason instanceof Error ? reason.message : "Gagal menyimpan akun.";
    } finally {
      saving = false;
    }
  }

  async function remove() {
    const target = deleteTarget;
    deleteDialog?.close();
    if (!target) return;
    try {
      await api.deleteCredential(target.id);
      items = items.filter((item) => item.id !== target.id);
      ontoast("Akun dihapus.");
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Gagal menghapus akun.";
    }
  }

  const inputClass = "h-10 w-full rounded-lg border border-line-field bg-field px-3 text-sm outline-none transition placeholder:text-fg-faint hover:border-line-strong focus-visible:border-accent/60 focus-visible:ring-1 focus-visible:ring-accent-link/40 sm:h-9";
  // Close only when the press started on the backdrop too, so dragging a
  // text selection out of an input does not close the form.
  let pressedBackdrop = false;
  const pressStart = (event: PointerEvent, target?: HTMLDialogElement) => { pressedBackdrop = event.target === target; };
  const closeOnBackdrop = (event: MouseEvent, target?: HTMLDialogElement) => {
    if (pressedBackdrop && event.target === target) target?.close();
    pressedBackdrop = false;
  };
</script>

<div class="space-y-4">
  <div class="grid gap-2 sm:grid-cols-3">
    {#each [["lock", "Password disimpan terenkripsi dan tidak bisa dibaca kembali, termasuk dari sini."], ["globe", "Hanya diisi di domain yang kamu izinkan, lewat HTTPS, dan ke kolom password."], ["shield", "AI menyebut nama akun ke browser_fill_credential; extension yang mengetik."]] as [icon, text] (icon)}
      <div class="flex items-start gap-2 rounded-lg border border-line bg-surface-raised p-3 text-xs text-fg-subtle"><Icon name={icon} size={15} class="mt-px text-accent-link" /><span>{text}</span></div>
    {/each}
  </div>

  {#if !encryptionConfigured}<p class="rounded-lg border border-warning/30 bg-warning/5 px-3 py-2 text-sm text-warning" role="alert">Enkripsi belum aktif di server ini: <code class="font-mono">security.encryption_key</code> kosong atau kurang dari 32 karakter. Isi dengan <code class="font-mono">openssl rand -hex 32</code> di config server, lalu restart.</p>{/if}
  {#if error}<p class="rounded-lg border border-danger/20 bg-danger/5 px-3 py-2 text-sm text-danger" role="alert">{error}</p>{/if}

  <section class="overflow-hidden rounded-xl border border-line bg-surface-raised">
    <header class="flex items-center justify-between gap-3 border-b border-line px-4 py-3">
      <h2 class="text-sm font-medium">Akun tersimpan {#if !loading}<span class="ml-1 rounded bg-surface-active px-1.5 py-0.5 text-[11px] font-medium text-fg-subtle">{items.length}</span>{/if}</h2>
      <button type="button" disabled={!encryptionConfigured} class="inline-flex h-9 items-center gap-1.5 rounded-md bg-accent px-3 text-sm font-medium text-accent-fg hover:bg-accent-hover disabled:opacity-50 sm:h-8" onclick={() => open(null)}><Icon name="plus" size={14} />Tambah akun</button>
    </header>
    {#if loading}
      <div class="divide-y divide-line" aria-busy="true" aria-label="Memuat akun">
        {#each Array(3) as _, index (index)}<div class="flex items-center gap-3 px-4 py-3.5"><div class="h-9 w-9 animate-pulse rounded-lg bg-surface-active"></div><div class="flex-1 space-y-2"><div class={["h-3 animate-pulse rounded bg-surface-active", ["w-32", "w-44", "w-28"][index]]}></div><div class="h-2.5 w-1/2 animate-pulse rounded bg-surface-active"></div></div></div>{/each}
      </div>
    {:else if !items.length}
      <div class="flex flex-col items-center px-4 py-12 text-center">
        <span class="grid h-11 w-11 place-items-center rounded-xl border border-line bg-surface-hover text-fg-subtle"><Icon name="key" size={20} /></span>
        <p class="mt-3 text-sm font-medium">Belum ada akun</p>
        <p class="mt-1 max-w-sm text-xs text-fg-subtle">Simpan akun situs yang sering dipakai, lalu minta AI login dengan menyebut nama akunnya.</p>
      </div>
    {:else}
      <ul class="divide-y divide-line">
        {#each items as item (item.id)}
          <li class="flex items-start gap-3 px-4 py-3 transition-colors hover:bg-surface-hover/40 sm:items-center">
            <span class="grid h-9 w-9 shrink-0 place-items-center rounded-lg border border-line bg-surface-hover text-fg-subtle"><Icon name="key" /></span>
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5"><span class="text-sm font-medium">{item.label || item.name}</span><code class="font-mono text-xs text-fg-faint">{item.name}</code>{#if item.hideUsername}<span class="rounded bg-surface-active px-1.5 py-0.5 text-[10px] font-medium text-fg-subtle">username disembunyikan</span>{/if}</div>
              <div class="mt-1 flex flex-wrap items-center gap-1.5 text-xs text-fg-subtle">
                {#if item.username}<span class="mr-1 break-all">{item.username}</span>{/if}
                {#each item.domains as domain (domain)}<span class="rounded bg-surface-active px-1.5 py-0.5 font-mono text-[11px] text-fg-muted">{domain}</span>{/each}
              </div>
            </div>
            <div class="flex shrink-0 items-center gap-0.5">
              <button type="button" aria-label={"Ubah " + (item.label || item.name)} title="Ubah" class="grid h-9 w-9 place-items-center rounded-md text-fg-subtle hover:bg-surface-hover hover:text-fg sm:h-8 sm:w-8" onclick={() => open(item)}><Icon name="pencil" size={15} /></button>
              <button type="button" aria-label={"Hapus " + (item.label || item.name)} title="Hapus" class="grid h-9 w-9 place-items-center rounded-md text-fg-subtle hover:bg-danger/10 hover:text-danger sm:h-8 sm:w-8" onclick={() => { deleteTarget = item; deleteDialog?.showModal(); }}><Icon name="trash" size={15} /></button>
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </section>
</div>

<dialog bind:this={dialog} class="m-auto w-[min(520px,calc(100%-1.5rem))] rounded-xl border border-line-strong bg-surface-raised p-0 text-fg shadow-2xl backdrop:bg-black/50" onpointerdown={(event) => pressStart(event, dialog)} onclick={(event) => closeOnBackdrop(event, dialog)}>
  <form onsubmit={save} autocomplete="off" class="flex max-h-[min(88vh,760px)] flex-col">
    <header class="flex items-start justify-between gap-3 border-b border-line px-4 py-3">
      <div><h3 class="text-sm font-semibold">{editing ? "Ubah akun" : "Tambah akun"}</h3><p class="mt-0.5 text-xs text-fg-subtle">Password tidak pernah ditampilkan lagi setelah disimpan.</p></div>
      <button type="button" aria-label="Tutup" class="grid h-8 w-8 place-items-center rounded-md text-fg-subtle hover:bg-surface-hover hover:text-fg" onclick={() => dialog?.close()}><Icon name="x" /></button>
    </header>
    <div class="grid gap-4 overflow-y-auto p-4">
      <div class="grid gap-3 sm:grid-cols-2">
        <label class="grid gap-1.5 text-xs font-medium text-fg-muted">Label<input class={inputClass} bind:value={form.label} placeholder="Toko Budi di Tokopedia" /></label>
        <label class="grid gap-1.5 text-xs font-medium text-fg-muted">Nama untuk AI<input class={inputClass + " font-mono"} bind:value={form.name} placeholder={slug(form.label) || "tokopedia-toko"} spellcheck="false" /><span class="font-normal text-fg-faint">Kosongkan untuk dibuat dari label.</span></label>
      </div>
      <label class="grid gap-1.5 text-xs font-medium text-fg-muted">Username / email <span class="sr-only">opsional</span><input class={inputClass} bind:value={form.username} spellcheck="false" placeholder="budi@example.com" /></label>
      <div class="grid gap-1.5 text-xs font-medium text-fg-muted">
        <label for="mcp-credential-password">Password {#if editing}<span class="font-normal text-fg-faint">(kosongkan untuk tetap memakai yang lama)</span>{/if}</label>
        <div class="flex gap-1.5">
          <input id="mcp-credential-password" class={inputClass} bind:value={form.password} type={showPassword ? "text" : "password"} autocomplete="new-password" placeholder={editing ? "••••••••" : ""} />
          <button type="button" aria-label={showPassword ? "Sembunyikan password" : "Tampilkan password"} class="grid h-10 w-10 shrink-0 place-items-center rounded-md border border-line text-fg-subtle hover:bg-surface-hover hover:text-fg sm:h-9 sm:w-9" onclick={() => (showPassword = !showPassword)}><Icon name={showPassword ? "eyeOff" : "eye"} size={15} /></button>
        </div>
      </div>
      <div class="grid gap-1.5 text-xs font-medium text-fg-muted">
        <label for="mcp-credential-domain">Domain yang diizinkan</label>
        <div class="flex gap-1.5">
          <input id="mcp-credential-domain" class={inputClass + " font-mono"} bind:value={form.domainInput} placeholder="tokopedia.com" spellcheck="false"
            onkeydown={(event) => { if (event.key === "Enter" || event.key === ",") { event.preventDefault(); addDomain(); } }} />
          <button type="button" disabled={!form.domainInput.trim()} class="h-10 shrink-0 rounded-md border border-line px-3 text-sm text-fg-muted hover:bg-surface-hover hover:text-fg disabled:opacity-50 sm:h-9" onclick={addDomain}>Tambah</button>
        </div>
        {#if form.domains.length}
          <div class="flex flex-wrap gap-1.5">
            {#each form.domains as domain (domain)}
              <span class="inline-flex items-center gap-1 rounded-md border border-line bg-surface-hover py-0.5 pl-2 pr-1 font-mono text-xs font-normal text-fg-muted">{domain}<button type="button" aria-label={"Hapus " + domain} class="grid h-5 w-5 place-items-center rounded text-fg-faint hover:bg-surface-active hover:text-fg" onclick={() => (form.domains = form.domains.filter((item) => item !== domain))}><Icon name="x" size={12} /></button></span>
            {/each}
          </div>
        {/if}
        <span class="font-normal text-fg-faint">Subdomain ikut cocok, mis. seller.tokopedia.com.</span>
      </div>
      <label class="flex cursor-pointer items-start justify-between gap-4 rounded-lg border border-line p-3">
        <span><span class="block text-sm font-medium">Sembunyikan username dari AI</span><span class="block text-xs text-fg-subtle">AI hanya melihat <code class="font-mono">{form.username ? masked(form.username) : "b***@example.com"}</code>. Username tetap diisi extension.</span></span>
        <input type="checkbox" bind:checked={form.hideUsername} class="mt-1 h-4 w-4 shrink-0 accent-[rgb(var(--c-accent))]" />
      </label>
      {#if formError}<p class="rounded-md border border-danger/20 bg-danger/5 px-3 py-2 text-sm text-danger" role="alert">{formError}</p>{/if}
    </div>
    <footer class="flex justify-end gap-2 border-t border-line px-4 py-3">
      <button type="button" class="h-10 rounded-md border border-line px-3 text-sm text-fg-muted hover:bg-surface-hover hover:text-fg sm:h-8" onclick={() => dialog?.close()}>Batal</button>
      <button type="submit" disabled={saving} class="h-10 rounded-md bg-accent px-3 text-sm font-medium text-accent-fg hover:bg-accent-hover disabled:opacity-50 sm:h-8">{saving ? "Menyimpan…" : editing ? "Simpan perubahan" : "Simpan akun"}</button>
    </footer>
  </form>
</dialog>

<dialog bind:this={deleteDialog} class="m-auto w-[min(400px,calc(100%-2rem))] rounded-xl border border-line-strong bg-surface-raised p-0 text-fg shadow-2xl backdrop:bg-black/50" onpointerdown={(event) => pressStart(event, deleteDialog)} onclick={(event) => closeOnBackdrop(event, deleteDialog)} onclose={() => (deleteTarget = null)}>
  {#if deleteTarget}
    <div class="p-4"><h3 class="text-sm font-semibold">Hapus akun?</h3><p class="mt-1.5 text-sm text-fg-subtle">{deleteTarget.label || deleteTarget.name} dihapus dari server ini dan tidak bisa dipakai AI lagi.</p></div>
    <div class="flex justify-end gap-2 border-t border-line px-4 py-2.5">
      <button type="button" class="h-9 rounded-md border border-line px-3 text-sm text-fg-muted hover:bg-surface-hover sm:h-8" onclick={() => deleteDialog?.close()}>Batal</button>
      <button type="button" class="h-9 rounded-md bg-danger px-3 text-sm font-medium text-white hover:bg-danger/90 sm:h-8" onclick={remove}>Hapus</button>
    </div>
  {/if}
</dialog>
