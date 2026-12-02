<script lang="ts">
	import { Pb } from '$lib/grpc';
	import { pivotQuery } from '$lib/stores/query';
	import type { CommunityDisplayMode } from '$lib/stores/communities';
	import CommunityPopover from './CommunityPopover.svelte';
	import ShieldAlert from '@lucide/svelte/icons/shield-alert';
	import Zap from '@lucide/svelte/icons/zap';
	import Tag from '@lucide/svelte/icons/tag';

	interface Props {
		raw: string;
		isLarge?: boolean;
		meta?: Pb.BGPCommunityMeta;
		mode?: CommunityDisplayMode;
		diffKind?: 'unchanged' | 'added' | 'removed';
		clickable?: boolean;
	}
	let {
		raw,
		isLarge = false,
		meta,
		mode = 'decoded',
		diffKind = 'unchanged',
		clickable = true
	}: Props = $props();

	let chipEl: HTMLElement | undefined = $state();
	let open = $state(false);
	let anchorRect = $state({ top: 0, bottom: 0, left: 0 });
	let hideTimer: ReturnType<typeof setTimeout> | null = null;

	const isDecoded = $derived(meta != null);
	const displayText = $derived.by(() => {
		const prefix = diffKind === 'added' ? '+' : diffKind === 'removed' ? '-' : '';
		if (!meta || mode === 'raw') return prefix + raw;
		return prefix + (meta.displayLabel || meta.name || raw);
	});

	const isBlackhole = $derived(
		meta != null && (meta.raw === '65535:666' || meta.name === 'BLACKHOLE')
	);

	const badgeClass = $derived.by(() => {
		if (diffKind === 'removed') {
			return 'lg-badge lg-badge-danger line-through opacity-70';
		}
		if (diffKind === 'added') {
			return 'lg-badge lg-badge-success font-bold';
		}
		if (!meta) {
			return isLarge ? 'lg-badge lg-badge-info' : 'lg-badge';
		}
		if (isBlackhole) return 'lg-badge lg-badge-danger';
		if (meta.category === Pb.CommunityCategory.ACTION) return 'lg-badge lg-badge-warning';
		if (meta.category === Pb.CommunityCategory.INFORMATIONAL) return 'lg-badge lg-badge-info';
		return isLarge ? 'lg-badge lg-badge-info' : 'lg-badge';
	});

	const fallbackTitle = $derived.by(() => {
		if (!meta) {
			return clickable ? `Pivot: bgp_community ${raw}` : raw;
		}
		const label = meta.displayLabel || meta.name || raw;
		return `${label} (${raw})${clickable ? ' — click to pivot' : ''}`;
	});

	function showPopover() {
		if (!meta) return;
		if (hideTimer) {
			clearTimeout(hideTimer);
			hideTimer = null;
		}
		if (chipEl) {
			const r = chipEl.getBoundingClientRect();
			anchorRect = { top: r.top, bottom: r.bottom, left: r.left };
		}
		open = true;
	}

	function scheduleHide() {
		if (hideTimer) clearTimeout(hideTimer);
		hideTimer = setTimeout(() => {
			open = false;
			hideTimer = null;
		}, 120);
	}

	function cancelHide() {
		if (hideTimer) {
			clearTimeout(hideTimer);
			hideTimer = null;
		}
	}

	function onKeyDown(e: KeyboardEvent) {
		if (e.key === 'Escape' && open) {
			open = false;
		}
	}
</script>

{#if clickable}
	<button
		bind:this={chipEl}
		type="button"
		class="{badgeClass} !px-1.5 !py-0 text-[10px] hover:underline"
		title={fallbackTitle}
		onclick={() => pivotQuery({ command: 'bgp_community', parameter: raw })}
		onmouseenter={showPopover}
		onmouseleave={scheduleHide}
		onfocus={showPopover}
		onblur={scheduleHide}
		onkeydown={onKeyDown}
	>
		{#if isDecoded && mode === 'decoded'}
			{#if isBlackhole}
				<ShieldAlert size={10} class="shrink-0" />
			{:else if meta?.category === Pb.CommunityCategory.ACTION}
				<Zap size={10} class="shrink-0" />
			{:else if meta?.category === Pb.CommunityCategory.INFORMATIONAL}
				<Tag size={10} class="shrink-0" />
			{/if}
		{/if}
		<span>{displayText}</span>
	</button>
{:else}
	<span
		bind:this={chipEl}
		role="note"
		class="{badgeClass} !px-1.5 !py-0 text-[10px]"
		title={fallbackTitle}
		onmouseenter={showPopover}
		onmouseleave={scheduleHide}
	>
		{#if isDecoded && mode === 'decoded'}
			{#if isBlackhole}
				<ShieldAlert size={10} class="shrink-0" />
			{:else if meta?.category === Pb.CommunityCategory.ACTION}
				<Zap size={10} class="shrink-0" />
			{:else if meta?.category === Pb.CommunityCategory.INFORMATIONAL}
				<Tag size={10} class="shrink-0" />
			{/if}
		{/if}
		<span>{displayText}</span>
	</span>
{/if}

{#if open && meta}
	<CommunityPopover
		{meta}
		{anchorRect}
		{clickable}
		onMouseEnter={cancelHide}
		onMouseLeave={scheduleHide}
	/>
{/if}
