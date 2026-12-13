<script lang="ts">
	import Sun from '@lucide/svelte/icons/sun';
	import Moon from '@lucide/svelte/icons/moon';
	import Monitor from '@lucide/svelte/icons/monitor';
	import { preference, cyclePreference } from '$lib/theme';

	let animateIcon = $state(false);

	const label = $derived.by(() => {
		switch ($preference) {
			case 'system':
				return 'Theme: System (switch to light)';
			case 'light':
				return 'Theme: Light (switch to dark)';
			case 'dark':
				return 'Theme: Dark (switch to system)';
		}
	});

	function handleClick() {
		animateIcon = true;
		cyclePreference();
	}
</script>

<button
	type="button"
	class="lg-btn lg-btn-ghost h-9 w-9 !p-0"
	aria-label={label}
	title={label}
	onclick={handleClick}
>
	{#key $preference}
		<span
			class="inline-flex items-center justify-center"
			class:lg-theme-icon-enter={animateIcon}
			aria-hidden="true"
		>
			{#if $preference === 'system'}
				<Monitor size={18} />
			{:else if $preference === 'light'}
				<Sun size={18} />
			{:else}
				<Moon size={18} />
			{/if}
		</span>
	{/key}
</button>

<style>
	@media (prefers-reduced-motion: no-preference) {
		.lg-theme-icon-enter {
			animation: lg-theme-icon-in 200ms cubic-bezier(0.22, 1, 0.36, 1);
		}
	}

	@keyframes lg-theme-icon-in {
		from {
			transform: scale(0.8) rotate(-25deg);
		}
		to {
			transform: scale(1) rotate(0deg);
		}
	}
</style>
