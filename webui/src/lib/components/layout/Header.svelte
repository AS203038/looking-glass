<script lang="ts">
	import { getEnv, parseLinks } from '$lib/env';
	import { history } from '$lib/stores/history';
	import { expandDock, peekSheet, sheetState } from '$lib/stores/sheet';
	import Menu from '@lucide/svelte/icons/menu';
	import X from '@lucide/svelte/icons/x';
	import ExternalLink from '@lucide/svelte/icons/external-link';
	import History from '@lucide/svelte/icons/history';
	import Keyboard from '@lucide/svelte/icons/keyboard';
	import ThemeToggle from './ThemeToggle.svelte';
	import HistoryDrawer from '../HistoryDrawer.svelte';
	import KeyboardShortcutsModal from '../KeyboardShortcutsModal.svelte';

	const env = getEnv();
	const links = parseLinks(env.PUBLIC_HEADER_LINKS);

	let drawerOpen = $state(false);
	let historyOpen = $state(false);
	let shortcutsOpen = $state(false);

	function closeDrawer() {
		drawerOpen = false;
	}

	function isEditableTarget(target: EventTarget | null): boolean {
		if (!(target instanceof HTMLElement)) return false;
		const tag = target.tagName;
		return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || target.isContentEditable;
	}

	function onKeyDown(e: KeyboardEvent) {
		if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'k') {
			e.preventDefault();
			expandDock();
			requestAnimationFrame(() => {
				const paramEl = document.getElementById('lg-param') as HTMLInputElement | null;
				const peerEl = document.getElementById('lg-peer-ip') as HTMLInputElement | null;
				const cmdEl = document.getElementById('lg-cmd') as HTMLSelectElement | null;
				const activePill = document.querySelector<HTMLButtonElement>(
					'[data-lg-action-pill][aria-pressed="true"], [data-lg-action-pill]'
				);
				if (paramEl && !paramEl.disabled) {
					paramEl.focus();
				} else if (peerEl) {
					peerEl.focus();
				} else if (cmdEl && cmdEl.offsetParent !== null) {
					cmdEl.focus();
				} else if (activePill) {
					activePill.focus();
				}
			});
			return;
		}

		if (e.key === 'Escape') {
			if (shortcutsOpen) {
				shortcutsOpen = false;
				return;
			}
			if (drawerOpen) {
				drawerOpen = false;
				return;
			}
			if (!historyOpen && ($sheetState === 'half' || $sheetState === 'full')) {
				peekSheet();
			}
			return;
		}

		if (isEditableTarget(e.target) || e.ctrlKey || e.metaKey || e.altKey) {
			return;
		}

		if (e.key === '/') {
			const searchEl = document.getElementById('lg-router-search') as HTMLInputElement | null;
			if (searchEl) {
				e.preventDefault();
				searchEl.focus();
			}
		} else if (e.key.toLowerCase() === 'h') {
			e.preventDefault();
			historyOpen = !historyOpen;
		} else if (e.key === '?') {
			e.preventDefault();
			shortcutsOpen = !shortcutsOpen;
		}
	}
</script>

<svelte:window onkeydown={onKeyDown} />

<header
	class="sticky top-0 z-30 border-b backdrop-blur-md"
	style="background-color: color-mix(in oklab, var(--color-bg-mantle) 85%, transparent); border-color: var(--color-border);"
>
	<div class="mx-auto flex h-14 max-w-7xl items-center gap-3 px-4 sm:px-6">
		<a
			href="/"
			class="flex min-w-0 items-center gap-3 text-base font-semibold tracking-wide uppercase"
		>
			{#if env.PUBLIC_HEADER_LOGO}
				<img src={env.PUBLIC_HEADER_LOGO} alt="Logo" class="h-8 w-auto shrink-0" />
			{/if}
			<span class="truncate">{env.PUBLIC_HEADER_TEXT || 'Looking Glass'}</span>
		</a>

		<nav class="ml-auto hidden items-center gap-1 md:flex">
			{#each links as { name, href }, i (i)}
				<a
					{href}
					target="_blank"
					rel="noopener noreferrer"
					class="lg-btn lg-btn-ghost lg-btn-sm h-9 px-3 text-sm"
				>
					<span>{name}</span>
					<ExternalLink size={14} class="opacity-60" />
				</a>
			{/each}
			{#if links.length > 0}
				<span
					class="mx-1 h-4 w-px"
					style="background-color: var(--color-border);"
					aria-hidden="true"
				></span>
			{/if}
			<button
				type="button"
				class="lg-btn lg-btn-ghost lg-btn-sm h-9 px-3 text-sm"
				onclick={() => (historyOpen = true)}
				aria-label="Open query history"
				title="Query history (H)"
			>
				<History size={16} />
				<span>History</span>
				{#if $history.length > 0}
					<span class="lg-badge lg-badge-sm">{$history.length}</span>
				{/if}
			</button>
			<button
				type="button"
				class="lg-btn lg-btn-ghost lg-btn-icon"
				onclick={() => (shortcutsOpen = true)}
				aria-label="Keyboard shortcuts"
				title="Keyboard shortcuts (?)"
			>
				<Keyboard size={17} />
			</button>
			<div class="ml-1"><ThemeToggle /></div>
		</nav>

		<div class="ml-auto flex items-center gap-1 md:hidden">
			<button
				type="button"
				class="lg-btn lg-btn-ghost lg-btn-icon relative"
				onclick={() => (historyOpen = true)}
				aria-label="Open query history"
				title="Query history"
			>
				<History size={18} />
				{#if $history.length > 0}
					<span
						class="lg-badge lg-badge-sm absolute -top-0.5 -right-0.5 px-1 text-[9px]"
						style="background-color: var(--color-accent); color: var(--color-on-accent); border-color: transparent;"
					>
						{$history.length}
					</span>
				{/if}
			</button>
			<ThemeToggle />
			{#if links.length > 0}
				<button
					type="button"
					class="lg-btn lg-btn-ghost lg-btn-icon"
					aria-label={drawerOpen ? 'Close navigation menu' : 'Open navigation menu'}
					aria-expanded={drawerOpen}
					onclick={() => (drawerOpen = !drawerOpen)}
				>
					{#if drawerOpen}<X size={18} />{:else}<Menu size={18} />{/if}
				</button>
			{/if}
		</div>
	</div>

	{#if drawerOpen}
		<div
			class="border-t md:hidden"
			style="background-color: var(--color-bg-mantle); border-color: var(--color-border);"
		>
			<nav class="mx-auto flex max-w-7xl flex-col gap-1 px-4 py-3 sm:px-6">
				{#each links as { name, href }, i (i)}
					<a
						{href}
						target="_blank"
						rel="noopener noreferrer"
						class="lg-btn lg-btn-ghost justify-start"
						onclick={closeDrawer}
					>
						<span>{name}</span>
						<ExternalLink size={14} class="ml-auto opacity-60" />
					</a>
				{/each}
			</nav>
		</div>
	{/if}
</header>

<HistoryDrawer open={historyOpen} onClose={() => (historyOpen = false)} />
<KeyboardShortcutsModal open={shortcutsOpen} onClose={() => (shortcutsOpen = false)} />
