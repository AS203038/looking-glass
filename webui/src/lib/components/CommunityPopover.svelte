<script lang="ts">
	import { Pb } from '$lib/grpc';
	import { portal } from '$lib/portal';
	import { communityCategoryLabel, communitySourceLabel } from '$lib/stores/communities';
	import ExternalLink from '@lucide/svelte/icons/external-link';

	interface Props {
		meta: Pb.BGPCommunityMeta;
		anchorRect: { top: number; bottom: number; left: number };
		clickable?: boolean;
		onMouseEnter?: () => void;
		onMouseLeave?: () => void;
		onClose?: () => void;
	}
	let { meta, anchorRect, clickable = true, onMouseEnter, onMouseLeave, onClose }: Props = $props();

	const MAX_POPOVER_W = 320;
	const MARGIN = 8;
	const GAP = 6;

	let popoverEl: HTMLDivElement | undefined = $state();
	let popoverHeight = $state(220);

	const pos = $derived.by(() => {
		const vw = typeof window !== 'undefined' ? window.innerWidth : 1024;
		const vh = typeof window !== 'undefined' ? window.innerHeight : 768;
		const popW = Math.min(MAX_POPOVER_W, vw - MARGIN * 2);
		const left = Math.max(MARGIN, Math.min(anchorRect.left, vw - popW - MARGIN));
		const spaceBelow = vh - anchorRect.bottom - MARGIN;
		const spaceAbove = anchorRect.top - MARGIN;
		const effectiveH = popoverHeight > 0 ? popoverHeight : 220;
		const preferAbove = spaceBelow < effectiveH + GAP && spaceAbove > spaceBelow;
		const top = preferAbove ? undefined : Math.max(MARGIN, anchorRect.bottom + GAP);
		const bottom = preferAbove ? Math.max(MARGIN, vh - anchorRect.top + GAP) : undefined;
		return { left, top, bottom };
	});

	const categoryLabel = $derived(communityCategoryLabel(meta.category));
	const sourceLabel = $derived(communitySourceLabel(meta.sourceKind));
	const typeLabel = $derived(
		meta.type === Pb.CommunityType.LARGE
			? 'Large'
			: meta.type === Pb.CommunityType.REGULAR
				? 'Standard'
				: ''
	);
	const isBlackhole = $derived(meta.raw === '65535:666' || meta.name === 'BLACKHOLE');
	const categoryBadgeClass = $derived(
		isBlackhole
			? 'lg-badge-danger'
			: meta.category === Pb.CommunityCategory.ACTION
				? 'lg-badge-warning'
				: meta.category === Pb.CommunityCategory.INFORMATIONAL
					? 'lg-badge-info'
					: ''
	);
	const safeUri = $derived.by(() => {
		const u = (meta.sourceUri ?? '').trim();
		return /^https?:\/\//i.test(u) ? u : '';
	});

	$effect(() => {
		if (typeof window === 'undefined' || !onClose) return;
		const onScroll = (e: Event) => {
			if (e.target instanceof Node && popoverEl?.contains(e.target)) return;
			onClose();
		};
		const onResize = () => onClose();
		window.addEventListener('scroll', onScroll, true);
		window.addEventListener('resize', onResize);
		return () => {
			window.removeEventListener('scroll', onScroll, true);
			window.removeEventListener('resize', onResize);
		};
	});
</script>

<div
	use:portal
	bind:this={popoverEl}
	bind:clientHeight={popoverHeight}
	data-lg-community-popover
	role="dialog"
	tabindex="-1"
	aria-label={`Community ${meta.displayLabel || meta.name || meta.raw}`}
	class="lg-card fixed z-[60] w-80 max-w-[calc(100vw-1rem)] p-3 font-sans text-xs shadow-lg"
	style="left: {pos.left}px; {pos.top !== undefined
		? `top: ${pos.top}px;`
		: `bottom: ${pos.bottom}px;`}"
	onmouseenter={onMouseEnter}
	onmouseleave={onMouseLeave}
>
	<div class="flex flex-wrap items-start justify-between gap-1.5">
		<div class="min-w-0 flex-1">
			<div class="truncate font-semibold" style="color: var(--color-fg);">
				{meta.displayLabel || meta.name || meta.raw}
			</div>
			{#if meta.name && meta.displayLabel && meta.name !== meta.displayLabel}
				<div class="truncate font-mono text-[10px]" style="color: var(--color-fg-subtle);">
					{meta.name}
				</div>
			{/if}
		</div>
		<div class="flex shrink-0 items-center gap-1">
			{#if categoryLabel}
				<span class="lg-badge {categoryBadgeClass} lg-badge-sm">
					{categoryLabel}
				</span>
			{/if}
			{#if typeLabel}
				<span class="lg-badge lg-badge-sm">{typeLabel}</span>
			{/if}
		</div>
	</div>

	<div class="mt-1.5 font-mono text-[11px]" style="color: var(--color-fg-muted);">
		{meta.raw}
	</div>

	{#if meta.description}
		<p class="mt-2 leading-relaxed" style="color: var(--color-fg);">
			{meta.description}
		</p>
	{/if}

	{#if (meta.fields ?? []).length > 0}
		<div
			class="mt-2 overflow-hidden rounded-md border"
			style="border-color: var(--color-border); background-color: var(--color-bg-inset);"
		>
			<table class="w-full text-left font-mono text-[11px]">
				<thead>
					<tr style="color: var(--color-fg-subtle);">
						<th class="px-2 py-1 font-normal">Field</th>
						<th class="px-2 py-1 font-normal">Value</th>
						<th class="px-2 py-1 font-normal">Meaning</th>
					</tr>
				</thead>
				<tbody>
					{#each meta.fields as f, fi (fi)}
						<tr class="border-t" style="border-color: var(--color-border);">
							<td class="px-2 py-1" style="color: var(--color-fg-muted);">{f.name || '—'}</td>
							<td class="px-2 py-1">{f.rawValue || '—'}</td>
							<td class="px-2 py-1 font-sans">{f.description || '—'}</td>
						</tr>
					{/each}
				</tbody>
			</table>
		</div>
	{/if}

	<div
		class="mt-2 flex flex-wrap items-center justify-between gap-2 border-t pt-2 text-[11px]"
		style="border-color: var(--color-border); color: var(--color-fg-subtle);"
	>
		<span class="truncate">
			{#if meta.ownerAsn}AS{meta.ownerAsn}{/if}
			{#if meta.ownerOrg}
				<span class="ml-1">{meta.ownerOrg}</span>
			{/if}
		</span>
		<div class="flex items-center gap-1.5">
			{#if sourceLabel}
				<span class="lg-badge lg-badge-sm">{sourceLabel}</span>
			{/if}
			{#if safeUri}
				<a
					href={safeUri}
					target="_blank"
					rel="noopener noreferrer"
					class="inline-flex items-center gap-0.5 hover:underline"
					style="color: var(--color-accent);"
				>
					<span>Docs</span>
					<ExternalLink size={10} />
				</a>
			{/if}
		</div>
	</div>

	{#if clickable}
		<div class="mt-1.5 text-[10px]" style="color: var(--color-fg-subtle);">
			Click chip to pivot: <span class="font-mono">bgp_community {meta.raw}</span>
		</div>
	{/if}
</div>
