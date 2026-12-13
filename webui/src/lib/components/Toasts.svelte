<script lang="ts">
	import { fade, fly } from 'svelte/transition';
	import { toasts, dismissToast, type Toast } from '$lib/toast';
	import { dockHeight } from '$lib/stores/sheet';
	import { transitionDuration } from '$lib/motion';
	import X from '@lucide/svelte/icons/x';
	import CircleAlert from '@lucide/svelte/icons/circle-alert';
	import CircleX from '@lucide/svelte/icons/circle-x';
	import CircleCheck from '@lucide/svelte/icons/circle-check';
	import Info from '@lucide/svelte/icons/info';

	function iconFor(kind: Toast['kind']) {
		switch (kind) {
			case 'error':
				return CircleX;
			case 'warning':
				return CircleAlert;
			case 'success':
				return CircleCheck;
			case 'info':
			default:
				return Info;
		}
	}

	function iconColorFor(kind: Toast['kind']): string {
		switch (kind) {
			case 'error':
				return 'var(--color-danger)';
			case 'warning':
				return 'var(--color-warning)';
			case 'success':
				return 'var(--color-success)';
			case 'info':
			default:
				return 'var(--color-info)';
		}
	}
</script>

<div
	class="pointer-events-none fixed right-4 z-50 flex w-full max-w-sm flex-col gap-2 sm:right-6"
	style="bottom: calc({Math.max(0, $dockHeight)}px + 12px);"
	aria-live="polite"
	aria-atomic="false"
>
	{#each $toasts as t (t.id)}
		{@const Icon = iconFor(t.kind)}
		<div
			class="lg-card pointer-events-auto flex items-start gap-2.5 p-3 shadow-lg"
			in:fly={{ y: 8, duration: transitionDuration(180) }}
			out:fade={{ duration: transitionDuration(140) }}
			role={t.kind === 'error' ? 'alert' : 'status'}
		>
			<Icon size={16} class="mt-0.5 shrink-0" style="color: {iconColorFor(t.kind)};" />
			<div class="min-w-0 flex-1">
				<p class="text-sm font-medium" style="color: var(--color-fg);">{t.title}</p>
				{#if t.message}
					<p class="mt-0.5 text-xs break-words" style="color: var(--color-fg-muted);">
						{t.message}
					</p>
				{/if}
			</div>
			{#if t.action}
				<button
					type="button"
					class="lg-btn lg-btn-outline lg-btn-sm shrink-0"
					onclick={() => {
						t.action?.onClick();
						dismissToast(t.id);
					}}
				>
					{t.action.label}
				</button>
			{/if}
			<button
				type="button"
				class="lg-btn lg-btn-ghost lg-btn-icon-sm shrink-0"
				aria-label="Dismiss"
				onclick={() => dismissToast(t.id)}
			>
				<X size={14} />
			</button>
		</div>
	{/each}
</div>
