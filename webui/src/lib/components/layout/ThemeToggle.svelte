<script lang="ts">
	import Sun from '@lucide/svelte/icons/sun';
	import Moon from '@lucide/svelte/icons/moon';
	import Monitor from '@lucide/svelte/icons/monitor';
	import { preference, cyclePreference } from '$lib/theme';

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
</script>

<button
	type="button"
	class="lg-btn lg-btn-ghost h-9 w-9 !p-0"
	aria-label={label}
	title={label}
	onclick={cyclePreference}
>
	{#if $preference === 'system'}
		<Monitor size={18} />
	{:else if $preference === 'light'}
		<Sun size={18} />
	{:else}
		<Moon size={18} />
	{/if}
</button>
