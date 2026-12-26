<script lang="ts">
  import Icon from "./Icon.svelte";

  interface Props {
    username: string;
    busy?: boolean;
    compact?: boolean;
    onlogout: () => void;
    ontoken: () => void;
  }
  let { username, busy = false, compact = false, onlogout, ontoken }: Props = $props();

  let open = $state(false);
  let root = $state<HTMLDivElement>();
  const initial = $derived(username.charAt(0).toUpperCase() || "?");

  function toggle() {
    open = !open;
    if (open) queueMicrotask(() => root?.querySelector<HTMLElement>("[role=menuitem]")?.focus());
  }
  function pick(action: () => void) {
    open = false;
    action();
  }
  function onkey(event: KeyboardEvent) {
    if (!open) return;
    if (event.key === "Escape") { event.preventDefault(); open = false; root?.querySelector<HTMLElement>("[aria-haspopup]")?.focus(); return; }
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      const items = [...(root?.querySelectorAll<HTMLElement>("[role=menuitem]") ?? [])];
      if (!items.length) return;
      event.preventDefault();
      const index = items.indexOf(document.activeElement as HTMLElement);
      items[(index + (event.key === "ArrowDown" ? 1 : items.length - 1) + (index < 0 ? 1 : 0)) % items.length]?.focus();
    }
  }
  function outside(event: PointerEvent) {
    if (open && root && !root.contains(event.target as Node)) open = false;
  }
</script>

<svelte:window onpointerdown={outside} onkeydown={onkey} />

<div class="relative" bind:this={root}>
  {#if compact}
    <button type="button" aria-haspopup="menu" aria-expanded={open} aria-label={"Akun " + username} title={username}
      class="grid h-9 w-9 place-items-center rounded-lg hover:bg-surface-hover" onclick={toggle}>
      <span class="grid h-7 w-7 place-items-center rounded-full bg-surface-active text-xs font-semibold text-fg-muted">{initial}</span>
    </button>
  {:else}
    <button type="button" aria-haspopup="menu" aria-expanded={open}
      class={["flex h-11 w-full items-center gap-2.5 rounded-lg px-2 text-left transition-colors hover:bg-surface-hover", open && "bg-surface-hover"]} onclick={toggle}>
      <span class="grid h-7 w-7 shrink-0 place-items-center rounded-full bg-surface-active text-xs font-semibold text-fg-muted">{initial}</span>
      <span class="min-w-0 flex-1 leading-4">
        <span class="block truncate text-[13px] font-medium text-fg">{username}</span>
        <span class="block text-[11px] text-fg-faint">Administrator</span>
      </span>
      <Icon name="chevron" size={14} class={["text-fg-faint transition-transform", open ? "" : "rotate-180"]} />
    </button>
  {/if}

  {#if open}
    <div role="menu" aria-label="Menu akun"
      class={["absolute z-40 w-56 ts-pop ts-pop-in rounded-xl border border-line bg-pop p-1.5", compact ? "right-0 top-full mt-1.5" : "bottom-full left-0 mb-1.5"]}>
      <div class="flex items-center gap-2.5 px-2.5 py-2">
        <span class="grid h-8 w-8 shrink-0 place-items-center rounded-full bg-surface-active text-sm font-semibold text-fg-muted">{initial}</span>
        <div class="min-w-0 leading-4"><div class="truncate text-sm font-medium">{username}</div><div class="text-xs text-fg-faint">Administrator server ini</div></div>
      </div>
      <div class="mx-1.5 my-1 h-px bg-line-strong/70"></div>
      <button type="button" role="menuitem" tabindex="-1" class="flex h-9 w-full items-center gap-2.5 rounded-lg px-2.5 text-left text-sm text-fg outline-none hover:bg-surface-hover focus-visible:bg-surface-hover" onclick={() => pick(ontoken)}><Icon name="key" size={15} />API token</button>
      <div class="mx-1.5 my-1 h-px bg-line-strong/70"></div>
      <button type="button" role="menuitem" tabindex="-1" disabled={busy} class="flex h-9 w-full items-center gap-2.5 rounded-lg px-2.5 text-left text-sm text-danger outline-none hover:bg-danger/10 focus-visible:bg-danger/10 disabled:opacity-50" onclick={() => pick(onlogout)}><Icon name="logout" size={15} />{busy ? "Keluar…" : "Logout"}</button>
    </div>
  {/if}
</div>
