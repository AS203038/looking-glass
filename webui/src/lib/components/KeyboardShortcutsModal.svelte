<script lang="ts">
	import { fade, fly } from 'svelte/transition';
	import { transitionDuration } from '$lib/motion';
	import { focusTrap } from '$lib/focusTrap';
	import X from '@lucide/svelte/icons/x';
	import Keyboard from '@lucide/svelte/icons/keyboard';

	interface Props {
		open: boolean;
		onClose: () => void;
	}
	let { open, onClose }: Props = $props();

	let closeBtnEl: HTMLButtonElement | undefined = $state();
	let previouslyFocused: HTMLElement | null = null;

	$effect(() => {
		if (open) {
			previouslyFocused =
				document.activeElement instanceof HTMLElement ? document.activeElement : null;
			requestAnimationFrame(() => {
				closeBtnEl?.focus();
			});
			return () => {
				previouslyFocused?.focus();
				previouslyFocused = null;
			};
		}
	});

	const SHORTCUTS = [
		{ keys: ['/'], desc: 'Focus router search filter' },
		{ keys: ['⌘K', 'Ctrl+K'], desc: 'Focus command parameter input' },
		{ keys: ['⌘↵', 'Ctrl+↵'], desc: 'Execute selected query' },
		{ keys: ['H'], desc: 'Toggle query history drawer' },
		{ keys: ['←', '→'], desc: 'Switch router tabs in results sheet' },
		{ keys: ['↑', '↓'], desc: 'Resize results sheet (when header focused)' },
		{ keys: ['Shift+Click'], desc: 'Execute table pivot immediately' },
		{ keys: ['Esc'], desc: 'Close modal/drawer or collapse results sheet' },
		{ keys: ['?'], desc: 'Toggle this shortcuts help dialog' }
	] as const;

	function onKeyDown(e: KeyboardEvent) {
		if (open && e.key === 'Escape') {
			e.preventDefault();
			onClose();
		}
	}
</script>

<svelte:window onkeydown={onKeyDown} />

{#if open}
	<div
		use:focusTrap={open}
		class="fixed inset-0 z-50 flex items-center justify-center p-4"
		role="dialog"
		aria-modal="true"
		aria-labelledby="lg-shortcuts-title"
	>
		<button
			type="button"
			class="fixed inset-0 bg-black/45 backdrop-blur-[1px]"
			aria-label="Close keyboard shortcuts"
			onclick={onClose}
			transition:fade={{ duration: transitionDuration(140) }}
		></button>

		<div
			class="lg-card relative z-10 w-full max-w-md overflow-hidden shadow-2xl"
			transition:fly={{ y: 12, duration: transitionDuration(160) }}
		>
			<header
				class="flex items-center gap-2 border-b px-4 py-3"
				style="border-color: var(--color-border);"
			>
				<Keyboard size={16} class="opacity-70" />
				<h2 id="lg-shortcuts-title" class="text-sm font-semibold tracking-wide uppercase">
					Keyboard Shortcuts
				</h2>
				<button
					bind:this={closeBtnEl}
					type="button"
					class="lg-btn lg-btn-ghost lg-btn-icon-sm ml-auto"
					aria-label="Close keyboard shortcuts"
					onclick={onClose}
				>
					<X size={16} />
				</button>
			</header>

			<ul class="divide-y p-2" style="border-color: var(--color-border);">
				{#each SHORTCUTS as s (s.desc)}
					<li
						class="flex items-center justify-between gap-4 px-2 py-2 text-xs"
						style="border-color: var(--color-border);"
					>
						<span style="color: var(--color-fg-muted);">{s.desc}</span>
						<span class="flex shrink-0 items-center gap-1">
							{#each s.keys as k, ki (k)}
								{#if ki > 0}
									<span class="text-[10px]" style="color: var(--color-fg-subtle);">/</span>
								{/if}
								<kbd class="lg-kbd">{k}</kbd>
							{/each}
						</span>
					</li>
				{/each}
			</ul>
		</div>
	</div>
{/if}
