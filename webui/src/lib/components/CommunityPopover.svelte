<script lang="ts">
	import { Pb } from '$lib/grpc';
	import { communityCategoryLabel, communitySourceLabel } from '$lib/stores/communities';
	import ExternalLink from '@lucide/svelte/icons/external-link';

	interface Props {
		meta: Pb.BGPCommunityMeta;
		anchorRect: { top: number; bottom: number; left: number };
		clickable?: boolean;
		onMouseEnter?: () => void;
		onMouseLeave?: () => void;
	}
	let { meta, anchorRect, clickable = true, onMouseEnter, onMouseLeave }: Props = $props();

	const POPOVER_W = 320;
	const MARGIN = 8;

	const pos = $derived.by(() => {
		const vw = typeof window !== 'undefined' ? window.innerWidth : 1024;
		const vh = typeof window !== 'undefined' ? window.innerHeight : 768;
		const left = Math.max(MARGIN, Math.min(anchorRect.left, vw - POPOVER_W - MARGIN));
		const preferAbove = anchorRect.bottom + 240 > vh && anchorRect.top > 240;
		const top = preferAbove ? undefined : Math.max(MARGIN, anchorRect.bottom + 6);
		const bottom = preferAbove ? Math.max(MARGIN, vh - anchorRect.top + 6) : undefined;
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
</script>

<div
	role="tooltip"
	class="lg-card fixed z-50 w-80 max-w-[calc(100vw-1rem)] p-3 font-sans text-xs shadow-lg"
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
				<span class="lg-badge {categoryBadgeClass} !px-1.5 !py-0 text-[10px]">
					{categoryLabel}
				</span>
			{/if}
			{#if typeLabel}
				<span class="lg-badge !px-1.5 !py-0 text-[10px]">{typeLabel}</span>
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
				<span class="lg-badge !px-1.5 !py-0 text-[10px]">{sourceLabel}</span>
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
