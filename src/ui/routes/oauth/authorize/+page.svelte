<script lang="ts">
  import { onMount } from "svelte";
  import BrandMark from "../../../lib/components/BrandMark.svelte";

  let params = $state<[string,string][]>([]);
  let error = $state("");
  let showPassword = $state(false);
  let username = $state("");
  let password = $state("");
  let csrfToken = $state("");
  let usernameInput: HTMLInputElement;
  let sessionState = $state<"checking" | "in" | "out">("checking");
  let sessionUsername = $state("");
  let clientName = $state("");
  let clientId = $state("");
  let scopeText = $state("mcp:tools");

  onMount(() => {
    const query = new URLSearchParams(window.location.search);
    params = [...query.entries()].filter(([key]) => key !== "error");
    csrfToken = document.querySelector('meta[name="toolsmith-oauth-csrf"]')?.getAttribute("content") ?? "";
    if (query.get("error") === "invalid_credentials") error = "Username atau password salah.";
    clientName = document.querySelector('meta[name="toolsmith-oauth-client"]')?.getAttribute("content") ?? "";
    clientId = query.get("client_id") ?? "";
    scopeText = query.get("scope") ?? "mcp:tools";
    fetch("/admin/session")
      .then((response) => response.json())
      .then((data) => {
        if (data && data.authenticated) {
          sessionUsername = data.username ?? "";
          sessionState = "in";
        } else {
          sessionState = "out";
          usernameInput?.focus();
        }
      })
      .catch(() => {
        sessionState = "out";
        usernameInput?.focus();
      });
  });

</script>

<svelte:head><title>Authorize MCP client — Toolsmith</title><meta name="description" content="Authorize an MCP client to connect to Toolsmith."/></svelte:head>

<div class="min-h-screen bg-canvas p-3 text-fg sm:p-5 lg:p-8">
  <main class="mx-auto grid min-h-[calc(100vh-1.5rem)] w-full max-w-6xl overflow-hidden rounded-2xl border border-line bg-surface shadow-card sm:min-h-[calc(100vh-2.5rem)] lg:min-h-[calc(100vh-4rem)] lg:grid-cols-2">
    <section class="relative hidden flex-col justify-between overflow-hidden border-r border-line bg-surface-raised p-10 lg:flex xl:p-14">
      <div class="flex items-center gap-3"><BrandMark size={36}/><span class="text-sm font-semibold tracking-tight">Toolsmith</span></div>
      <div class="my-12 max-w-lg"><p class="mb-4 text-xs font-medium uppercase tracking-[.16em] text-fg-subtle">Secure authorization</p><h1 class="max-w-md text-4xl font-semibold leading-[1.12] tracking-[-.045em] xl:text-[3.25rem]">Connect your<br/>tools.</h1><p class="mt-5 max-w-sm text-sm leading-6 text-fg-subtle">Berikan izin kepada client MCP untuk mengakses instance Toolsmith Anda.</p><div class="mt-12 flex items-center gap-3"><div class="grid h-10 w-10 place-items-center rounded-xl border border-line bg-surface text-accent-link"><svg viewBox="0 0 24 24" class="h-[18px] w-[18px]" fill="none" stroke="currentColor" stroke-width="1.6"><path d="M12 3 4.5 7v10L12 21l7.5-4V7L12 3Z"/><path d="m9 12 2 2 4-4"/></svg></div><div class="text-xs text-fg-subtle">Authorization is protected by your administrator credentials.</div></div></div>
      <p class="text-xs text-fg-faint">Toolsmith · OAuth authorization</p>
    </section>
    <section class="flex min-w-0 items-center justify-center px-5 py-12 sm:px-10 lg:px-12 xl:px-16">
      <div class="w-full max-w-[380px]">
        <div class="mb-8 flex items-center gap-3 lg:hidden"><BrandMark size={34}/><span class="text-sm font-semibold tracking-tight">Toolsmith</span></div>
{#if sessionState === "checking"}
        <p class="text-sm text-fg-subtle">Memeriksa sesi…</p>
      {:else if sessionState === "in"}
        <div class="mb-8"><p class="mb-3 text-xs font-medium uppercase tracking-[.16em] text-fg-subtle">MCP authorization</p><h2 class="text-2xl font-semibold tracking-tight">Setujui koneksi</h2><p class="mt-2 text-sm leading-6 text-fg-subtle">Anda sudah login sebagai <strong class="text-fg">{sessionUsername}</strong>. Client berikut meminta akses ke instance Toolsmith ini.</p></div>
        <form method="POST" action="/oauth/authorize" class="space-y-5">
          {#each params as [key,value]}<input type="hidden" name={key} value={value}/>{/each}
          <input type="hidden" name="_oauth_csrf" value={csrfToken}/>
          <div class="rounded-lg border border-line bg-surface-raised px-3.5 py-3 text-sm"><p class="font-medium">{clientName || clientId}</p><p class="mt-1 text-fg-subtle">Scope yang diminta: {scopeText}</p></div>
          <div class="flex gap-3">
            <button type="submit" name="decision" value="deny" formnovalidate class="flex-1 rounded-lg border border-line bg-button px-4 py-3 text-sm font-medium dark:border-transparent transition hover:bg-surface-hover">Tolak</button>
            <button type="submit" name="decision" value="approve" formnovalidate class="flex-1 rounded-lg bg-accent px-4 py-3 text-sm font-medium text-accent-fg transition hover:bg-accent-hover">Setujui</button>
          </div>
        </form>
      {:else}
        <div class="mb-8"><p class="mb-3 text-xs font-medium uppercase tracking-[.16em] text-fg-subtle">MCP authorization</p><h2 class="text-2xl font-semibold tracking-tight">Login administrator</h2><p class="mt-2 text-sm leading-6 text-fg-subtle">Masukkan kredensial administrator untuk melanjutkan koneksi.</p></div>
        <form method="POST" action="/oauth/authorize" class="space-y-5">
          {#each params as [key,value]}<input type="hidden" name={key} value={value}/>{/each}
          <input type="hidden" name="_oauth_csrf" value={csrfToken}/>
          <div><label for="oauth-username" class="mb-2 block text-sm font-medium">Username</label><input bind:this={usernameInput} id="oauth-username" name="username" bind:value={username} required autocomplete="username" autocapitalize="none" spellcheck="false" class="w-full rounded-lg border border-line-field bg-field px-3.5 py-3 text-sm outline-none transition focus:border-accent/60 focus:ring-2 focus:ring-accent-link/10" placeholder="Masukkan username"/></div>
          <div><label for="oauth-password" class="mb-2 block text-sm font-medium">Password</label><div class="flex items-center rounded-lg border border-line-field bg-field transition focus-within:border-accent focus-within:ring-2 focus-within:ring-accent-link/10"><input id="oauth-password" name="password" bind:value={password} required type={showPassword?"text":"password"} autocomplete="current-password" class="min-w-0 flex-1 rounded-lg bg-transparent px-3.5 py-3 text-sm outline-none focus-visible:ring-0" placeholder="Masukkan password"/><button type="button" class="mr-1.5 grid h-8 w-8 place-items-center rounded-md text-fg-subtle hover:bg-surface-hover hover:text-fg" aria-label={showPassword?"Sembunyikan password":"Tampilkan password"} onclick={()=>showPassword=!showPassword}><svg viewBox="0 0 24 24" class="h-[18px] w-[18px]" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M2.5 12s3.5-7 9.5-7 9.5 7 9.5 7-3.5 7-9.5 7-9.5-7-9.5-7Z"/><circle cx="12" cy="12" r="2.5"/></svg></button></div></div>
          {#if error}<p class="rounded-lg border border-danger/20 bg-danger/5 px-3 py-2.5 text-sm text-danger" role="alert">{error}</p>{/if}
          <button type="submit" class="w-full rounded-lg bg-accent px-4 py-3 text-sm font-medium text-accent-fg transition hover:bg-accent-hover">Authorize connection</button>
        </form>
      {/if}
        <p class="mt-8 border-t border-line pt-5 text-center text-xs text-fg-faint">Secure administrator access</p>
      </div>
    </section>
  </main>
</div>
