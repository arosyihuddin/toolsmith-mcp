<script lang="ts">
  import { onMount } from "svelte";
  import BrandMark from "../lib/components/BrandMark.svelte";
  import AdminApp from "../lib/admin/AdminApp.svelte";

  type AdminSession = { configured: boolean; authenticated: boolean; username?: string; csrfToken: string };
  let session = $state<AdminSession | null>(null);
  let loading = $state(true);
  let busy = $state(false);
  let error = $state("");
  let notice = $state("");
  let toastTimer: ReturnType<typeof setTimeout> | undefined;
  let username = $state("");
  let password = $state("");
  let confirmPassword = $state("");
  let setupToken = $state("");
  let publicUrl = $state("");
  let showPassword = $state(false);
  let showConfirmPassword = $state(false);

  onMount(() => {
    void loadSession();
    return () => { if (toastTimer) clearTimeout(toastTimer); };
  });

  function showToast(message: string) {
    notice = message;
    if (toastTimer) clearTimeout(toastTimer);
    toastTimer = setTimeout(() => { notice = ""; }, 3000);
  }

  async function loadSession() {
    loading = true;
    error = "";
    try {
      const response = await fetch("/admin/session", { cache: "no-store", credentials: "same-origin" });
      const result = await response.json();
      if (!response.ok) throw new Error(result.error ?? "Tidak dapat memeriksa status autentikasi server.");
      session = result;
    } catch (reason) {
      session = null;
      error = reason instanceof Error ? reason.message : "Server autentikasi tidak tersedia.";
    } finally { loading = false; }
  }

  async function postForm(path: string, values: Record<string, string>) {
    if (!session) return false;
    busy = true;
    error = "";
    notice = "";
    try {
      const response = await fetch(path, {
        method: "POST",
        credentials: "same-origin",
        cache: "no-store",
        headers: { "content-type": "application/x-www-form-urlencoded", accept: "application/json" },
        body: new URLSearchParams({ ...values, _csrf: session.csrfToken })
      });
      const result = await response.json().catch(() => ({}));
      if (!response.ok) throw new Error(result.error ?? "Permintaan gagal.");
      await loadSession();
      showToast("Berhasil.");
      return true;
    } catch (reason) {
      error = reason instanceof Error ? reason.message : "Terjadi kesalahan.";
      return false;
    } finally { busy = false; }
  }

  async function submitSetup(event: SubmitEvent) {
    event.preventDefault();
    if (password !== confirmPassword) { error = "Konfirmasi password tidak cocok."; return; }
    const ok = await postForm("/setup", { setup_token: setupToken, username, password, confirm: confirmPassword, public_url: publicUrl });
    if (ok) { password = ""; confirmPassword = ""; setupToken = ""; }
  }

  async function submitLogin(event: SubmitEvent) {
    event.preventDefault();
    const ok = await postForm("/admin/login", { username, password });
    if (ok) password = "";
  }

  let firstField = $state<HTMLInputElement>();
  // Put the cursor in the first field as soon as the form appears.
  $effect(() => { if (!loading && session && !session.authenticated) firstField?.focus(); });

  async function logout() {
    const ok = await postForm("/admin/logout", {});
    if (ok) showToast("Anda telah logout.");
  }

</script>

<svelte:head>
  <title>Toolsmith — Secure MCP Server</title>
  <meta name="description" content="Manage your Toolsmith MCP server securely." />
</svelte:head>

{#if !loading && session?.authenticated}
  <AdminApp username={session.username ?? ""} csrfToken={session.csrfToken} {busy} onlogout={logout} ontoast={showToast} />
{:else}
<div class="flex min-h-screen flex-col bg-surface text-fg">
  <main class="flex flex-1 items-start justify-center px-5 pb-16 pt-16 sm:items-center sm:pt-0">
    <div class="w-full max-w-[380px]">
      <div class="mb-8 flex flex-col items-center text-center">
        <BrandMark size={44} />
        {#if loading}
          <div class="mt-6 h-7 w-52 animate-pulse rounded-lg bg-field"></div>
          <div class="mt-3 h-4 w-64 animate-pulse rounded-lg bg-field"></div>
        {:else}
          <h1 class="mt-6 text-2xl font-semibold tracking-[-0.025em]">{!session ? "Server tidak tersedia" : !session.configured ? "Buat akun administrator" : "Masuk ke Toolsmith"}</h1>
          <p class="mt-2 max-w-[34ch] text-[15px] leading-6 text-fg-subtle">{!session ? "Status autentikasi server tidak bisa diperiksa." : !session.configured ? "Akun ini mengelola server MCP di komputer ini." : "Kelola server MCP di komputer ini."}</p>
        {/if}
      </div>

      {#if loading}
        <div class="space-y-3" aria-busy="true" aria-label="Memeriksa konfigurasi"><div class="h-11 animate-pulse rounded-xl bg-field"></div><div class="h-11 animate-pulse rounded-xl bg-field"></div><div class="h-11 animate-pulse rounded-xl bg-field"></div></div>
      {:else if !session}
        {#if error}<p class="mb-4 rounded-xl border border-danger/25 bg-danger/5 px-3.5 py-2.5 text-sm text-danger" role="alert">{error}</p>{/if}
        <button class="h-11 w-full rounded-xl bg-button text-[15px] font-medium text-fg ring-1 ring-line transition hover:bg-surface-hover dark:ring-transparent" onclick={loadSession}>Coba lagi</button>
      {:else if !session.configured}
        <form onsubmit={submitSetup} class="space-y-4">
          <div><label class="mb-1.5 block text-sm font-medium text-fg-muted" for="setup-token">Setup token</label><input id="setup-token" bind:this={firstField} bind:value={setupToken} required autocomplete="off" spellcheck="false" class="h-11 w-full rounded-xl border border-line-field bg-field px-3.5 text-[15px] text-fg outline-none transition placeholder:text-fg-faint hover:border-line-strong focus:border-accent/60 focus:ring-2 focus:ring-accent-link/15 font-mono text-sm" placeholder="Dari perintah toolsmith setup-token"/></div>
          <div><label class="mb-1.5 block text-sm font-medium text-fg-muted" for="setup-username">Username</label><input id="setup-username" bind:value={username} required minlength="3" maxlength="32" pattern="[A-Za-z0-9._-]+" autocomplete="username" autocapitalize="none" spellcheck="false" class="h-11 w-full rounded-xl border border-line-field bg-field px-3.5 text-[15px] text-fg outline-none transition placeholder:text-fg-faint hover:border-line-strong focus:border-accent/60 focus:ring-2 focus:ring-accent-link/15" placeholder="Huruf, angka, titik, atau garis"/></div>
          <div><label class="mb-1.5 block text-sm font-medium text-fg-muted" for="setup-password">Password</label><div class="relative"><input id="setup-password" bind:value={password} required minlength="8" maxlength="1024" type={showPassword?"text":"password"} autocomplete="new-password" class="h-11 w-full rounded-xl border border-line-field bg-field px-3.5 text-[15px] text-fg outline-none transition placeholder:text-fg-faint hover:border-line-strong focus:border-accent/60 focus:ring-2 focus:ring-accent-link/15 pr-11" placeholder="Minimal 8 karakter"/><button type="button" class="absolute right-1.5 top-1/2 grid h-8 w-8 -translate-y-1/2 place-items-center rounded-lg text-fg-subtle transition hover:bg-surface-hover hover:text-fg" aria-label={showPassword?"Sembunyikan password":"Tampilkan password"} aria-pressed={showPassword} onclick={()=>showPassword=!showPassword}>{#if showPassword}<svg viewBox="0 0 24 24" class="h-[17px] w-[17px]" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 3l18 18"/><path d="M10.6 10.6a2 2 0 0 0 2.8 2.8"/><path d="M9.9 5.2A10.8 10.8 0 0 1 12 5c5 0 8.5 4.5 9.5 7a11.8 11.8 0 0 1-3.1 4.2"/><path d="M6.2 6.2A12.5 12.5 0 0 0 2.5 12c1 2.5 4.5 7 9.5 7a10.4 10.4 0 0 0 3.1-.5"/></svg>{:else}<svg viewBox="0 0 24 24" class="h-[17px] w-[17px]" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2.5 12s3.5-7 9.5-7 9.5 7 9.5 7-3.5 7-9.5 7-9.5-7-9.5-7Z"/><circle cx="12" cy="12" r="2.5"/></svg>{/if}</button></div></div>
          <div><label class="mb-1.5 block text-sm font-medium text-fg-muted" for="setup-confirm">Ulangi password</label><div class="relative"><input id="setup-confirm" bind:value={confirmPassword} required minlength="8" maxlength="1024" type={showConfirmPassword?"text":"password"} autocomplete="new-password" class="h-11 w-full rounded-xl border border-line-field bg-field px-3.5 text-[15px] text-fg outline-none transition placeholder:text-fg-faint hover:border-line-strong focus:border-accent/60 focus:ring-2 focus:ring-accent-link/15 pr-11" placeholder="Ketik ulang password"/><button type="button" class="absolute right-1.5 top-1/2 grid h-8 w-8 -translate-y-1/2 place-items-center rounded-lg text-fg-subtle transition hover:bg-surface-hover hover:text-fg" aria-label={showConfirmPassword?"Sembunyikan ulangi password":"Tampilkan ulangi password"} aria-pressed={showConfirmPassword} onclick={()=>showConfirmPassword=!showConfirmPassword}>{#if showConfirmPassword}<svg viewBox="0 0 24 24" class="h-[17px] w-[17px]" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 3l18 18"/><path d="M10.6 10.6a2 2 0 0 0 2.8 2.8"/><path d="M9.9 5.2A10.8 10.8 0 0 1 12 5c5 0 8.5 4.5 9.5 7a11.8 11.8 0 0 1-3.1 4.2"/><path d="M6.2 6.2A12.5 12.5 0 0 0 2.5 12c1 2.5 4.5 7 9.5 7a10.4 10.4 0 0 0 3.1-.5"/></svg>{:else}<svg viewBox="0 0 24 24" class="h-[17px] w-[17px]" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2.5 12s3.5-7 9.5-7 9.5 7 9.5 7-3.5 7-9.5 7-9.5-7-9.5-7Z"/><circle cx="12" cy="12" r="2.5"/></svg>{/if}</button></div></div>
          <div><label class="mb-1.5 block text-sm font-medium text-fg-muted" for="public-url">Public URL <span class="font-normal text-fg-faint">(opsional)</span></label><input id="public-url" bind:value={publicUrl} type="url" class="h-11 w-full rounded-xl border border-line-field bg-field px-3.5 text-[15px] text-fg outline-none transition placeholder:text-fg-faint hover:border-line-strong focus:border-accent/60 focus:ring-2 focus:ring-accent-link/15" placeholder="https://mcp.example.com"/></div>
          {#if error}<p class="rounded-xl border border-danger/25 bg-danger/5 px-3.5 py-2.5 text-sm text-danger" role="alert">{error}</p>{/if}
          <button type="submit" disabled={busy} class="h-11 w-full rounded-xl bg-accent text-[15px] font-medium text-accent-fg transition hover:bg-accent-hover disabled:cursor-wait disabled:opacity-60">{busy?"Menyimpan…":"Buat akun"}</button>
          <p class="text-center text-sm leading-5 text-fg-faint">Akun pertama hanya bisa dibuat sekali.</p>
        </form>
      {:else}
        <form onsubmit={submitLogin} class="space-y-4">
          <div><label class="mb-1.5 block text-sm font-medium text-fg-muted" for="login-username">Username</label><input id="login-username" bind:this={firstField} bind:value={username} required minlength="3" maxlength="32" autocomplete="username" autocapitalize="none" spellcheck="false" class="h-11 w-full rounded-xl border border-line-field bg-field px-3.5 text-[15px] text-fg outline-none transition placeholder:text-fg-faint hover:border-line-strong focus:border-accent/60 focus:ring-2 focus:ring-accent-link/15" placeholder="Username Anda"/></div>
          <div><label class="mb-1.5 block text-sm font-medium text-fg-muted" for="login-password">Password</label><div class="relative"><input id="login-password" bind:value={password} required  maxlength="1024" type={showPassword?"text":"password"} autocomplete="current-password" class="h-11 w-full rounded-xl border border-line-field bg-field px-3.5 text-[15px] text-fg outline-none transition placeholder:text-fg-faint hover:border-line-strong focus:border-accent/60 focus:ring-2 focus:ring-accent-link/15 pr-11" placeholder="Password Anda"/><button type="button" class="absolute right-1.5 top-1/2 grid h-8 w-8 -translate-y-1/2 place-items-center rounded-lg text-fg-subtle transition hover:bg-surface-hover hover:text-fg" aria-label={showPassword?"Sembunyikan password":"Tampilkan password"} aria-pressed={showPassword} onclick={()=>showPassword=!showPassword}>{#if showPassword}<svg viewBox="0 0 24 24" class="h-[17px] w-[17px]" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 3l18 18"/><path d="M10.6 10.6a2 2 0 0 0 2.8 2.8"/><path d="M9.9 5.2A10.8 10.8 0 0 1 12 5c5 0 8.5 4.5 9.5 7a11.8 11.8 0 0 1-3.1 4.2"/><path d="M6.2 6.2A12.5 12.5 0 0 0 2.5 12c1 2.5 4.5 7 9.5 7a10.4 10.4 0 0 0 3.1-.5"/></svg>{:else}<svg viewBox="0 0 24 24" class="h-[17px] w-[17px]" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2.5 12s3.5-7 9.5-7 9.5 7 9.5 7-3.5 7-9.5 7-9.5-7-9.5-7Z"/><circle cx="12" cy="12" r="2.5"/></svg>{/if}</button></div></div>
          {#if error}<p class="rounded-xl border border-danger/25 bg-danger/5 px-3.5 py-2.5 text-sm text-danger" role="alert">{error}</p>{/if}
          <button type="submit" disabled={busy} class="h-11 w-full rounded-xl bg-accent text-[15px] font-medium text-accent-fg transition hover:bg-accent-hover disabled:cursor-wait disabled:opacity-60">{busy?"Memverifikasi…":"Masuk"}</button>
        </form>
      {/if}
    </div>
  </main>
</div>
{/if}
{#if notice}<div class="fixed bottom-5 right-5 z-50 flex max-w-[calc(100vw-2.5rem)] items-center gap-2 rounded-xl border border-success/20 bg-surface-raised px-4 py-3 text-sm text-fg shadow-card" role="status" aria-live="polite"><span class="grid h-5 w-5 shrink-0 place-items-center rounded-full bg-success/10 text-success">✓</span><span>{notice}</span></div>{/if}
