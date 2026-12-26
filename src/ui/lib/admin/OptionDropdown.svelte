<script lang="ts" generics="T extends string">
  import Icon from "./Icon.svelte";

  interface Option { value: T; label: string; description?: string; icon?: string; tone?: string }
  interface Props {
    value: T;
    options: Option[];
    label: string;
    disabled?: boolean;
    onchange: (value: T) => void;
  }
  let { value, options, label, disabled = false, onchange }: Props = $props();

  let open = $state(false);
  let root = $state<HTMLDivElement>();
  let menu = $state<HTMLDivElement>();
  let alignRight = $state(true);
  let dropUp = $state(false);
  let active = $state(0);
  const current = $derived(options.find((option) => option.value === value) ?? options[0]);

  function toggle() {
    if (disabled) return;
    if (open) { open = false; return; }
    const rect = root?.getBoundingClientRect();
    if (rect) {
      alignRight = rect.right > 280;
      dropUp = window.innerHeight - rect.bottom < 300 && rect.top > 300;
    }
    active = Math.max(0, options.findIndex((option) => option.value === value));
    open = true;
    queueMicrotask(() => menu?.querySelector<HTMLElement>(`[data-index="${active}"]`)?.focus());
  }
  function choose(option: Option) {
    open = false;
    if (option.value !== value) onchange(option.value);
  }
  function onkey(event: KeyboardEvent) {
    if (!open) return;
    if (event.key === "Escape") { event.preventDefault(); open = false; root?.querySelector("button")?.focus(); return; }
    if (event.key === "ArrowDown" || event.key === "ArrowUp") {
      event.preventDefault();
      active = (active + (event.key === "ArrowDown" ? 1 : options.length - 1)) % options.length;
      menu?.querySelector<HTMLElement>(`[data-index="${active}"]`)?.focus();
    }
  }
  function outside(event: PointerEvent) {
    if (open && root && !root.contains(event.target as Node)) open = false;
  }
</script>

<svelte:window onpointerdown={outside} onkeydown={onkey} />

<div class="relative shrink-0" bind:this={root}>
  <button type="button" aria-label={label} title={label} aria-haspopup="listbox" aria-expanded={open} {disabled}
    class="inline-flex h-7 max-w-[11rem] items-center gap-1.5 rounded-md border border-line/70 bg-surface-raised px-2 text-xs text-fg transition-colors hover:border-line-strong hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent/50 disabled:opacity-50"
    onclick={toggle}>
    {#if current?.icon}<Icon name={current.icon} size={13} class={current.tone ?? "text-fg-subtle"} />{/if}
    <span class="truncate">{current?.label}</span>
    <Icon name="chevron" size={13} class={["text-fg-faint transition-transform", open && "rotate-180"]} />
  </button>
  {#if open}
    <div bind:this={menu} role="listbox" aria-label={label}
      class={["absolute z-30 w-64 rounded-lg border border-line-strong bg-surface-raised p-1 shadow-xl", alignRight ? "right-0" : "left-0", dropUp ? "bottom-full mb-1" : "top-full mt-1"]}>
      {#each options as option, index (option.value)}
        <button type="button" role="option" aria-selected={option.value === value} data-index={index} tabindex="-1"
          class={["flex w-full items-start gap-2.5 rounded-md px-2.5 py-2 text-left outline-none transition-colors hover:bg-surface-hover focus-visible:bg-surface-hover", option.value === value && "bg-surface-hover/70"]}
          onclick={() => choose(option)}>
          {#if option.icon}<Icon name={option.icon} size={15} class={["mt-px", option.tone ?? "text-fg-subtle"]} />{/if}
          <span class="min-w-0 flex-1">
            <span class="block text-sm text-fg">{option.label}</span>
            {#if option.description}<span class="mt-0.5 block text-xs leading-4 text-fg-subtle">{option.description}</span>{/if}
          </span>
          {#if option.value === value}<Icon name="check" size={14} class="mt-0.5 text-accent" />{/if}
        </button>
      {/each}
    </div>
  {/if}
</div>
