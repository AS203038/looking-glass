<script lang="ts">
	import { onMount } from 'svelte';
	import { browser } from '$app/env';
	import { selectedRouters, toggleSelection, clearSelection } from '$lib/stores/routers';
	import {
		COMMANDS,
		COMMANDS_NO_PARAM,
		command,
		parameter,
		hasRun,
		isRunning,
		cancelRun,
		run,
		parsePeerRoutesParam,
		formatPeerRoutesParam,
		type CommandValue,
		type PeerRouteQueryTypeName
	} from '$lib/stores/query';
	import {
		collapseDock,
		dockExpandedInFull,
		dockHeight,
		expandDock,
		sheetState,
		toggleSheet
	} from '$lib/stores/sheet';
	import { history } from '$lib/stores/history';
	import {
		communityCatalog,
		communityCatalogGroup,
		communityCatalogGroupLabel,
		communityCategoryLabel,
		communitySourceLabel,
		ensureCommunityCatalog,
		filterCommunityCatalog
	} from '$lib/stores/communities';
	import { Pb } from '$lib/grpc';
	import { getEnv } from '$lib/env';
	import { buildCliCommand } from '$lib/cliCommand';
	import { buildShareUrl } from '$lib/urlSync';
	import { pushToast } from '$lib/toast';
	import ChevronDown from '@lucide/svelte/icons/chevron-down';
	import ChevronRight from '@lucide/svelte/icons/chevron-right';
	import ChevronUp from '@lucide/svelte/icons/chevron-up';
	import CircleAlert from '@lucide/svelte/icons/circle-alert';
	import Play from '@lucide/svelte/icons/play';
	import RouterIcon from '@lucide/svelte/icons/router';
	import Share2 from '@lucide/svelte/icons/share-2';
	import Square from '@lucide/svelte/icons/square';
	import Terminal from '@lucide/svelte/icons/terminal';
	import X from '@lucide/svelte/icons/x';

	const NET_COMMANDS = COMMANDS.filter((c) => !c.value.startsWith('bgp_'));
	const BGP_COMMANDS = COMMANDS.filter((c) => c.value.startsWith('bgp_'));
	const SHORT_LABEL: Record<CommandValue, string> = {
		ping: 'Ping',
		traceroute: 'Traceroute',
		bgp_summary: 'Summary',
		bgp_route: 'Route',
		bgp_community: 'Community',
		bgp_aspath_regex: 'AS-Path',
		bgp_peer_routes: 'Peer Routes'
	};

	let dockEl: HTMLElement | null = $state(null);
	let paramInputEl: HTMLInputElement | undefined = $state();
	let paramContainerEl: HTMLDivElement | undefined = $state();
	let routerPopoverWrapEl: HTMLDivElement | undefined = $state();
	let routerPopoverOpen = $state(false);
	let commDropdownOpen = $state(false);
	let commActiveIdx = $state(0);

	const currentMeta = $derived(COMMANDS.find((c) => c.value === $command));
	const placeholder = $derived(currentMeta?.placeholder ?? 'Parameter…');
	const paramOptional = $derived(
		$command !== '' && (COMMANDS_NO_PARAM as readonly string[]).includes($command)
	);
	const isPeerRoutes = $derived($command === 'bgp_peer_routes');
	const isCommunityCmd = $derived($command === 'bgp_community');
	const isCollapsedInFull = $derived($sheetState === 'full' && !$dockExpandedInFull);

	const peerParsed = $derived(parsePeerRoutesParam($parameter));

	const paramHistory = $derived.by(() => {
		if (!$command) return [];
		const params = new Set<string>();
		for (const h of $history) {
			if (h.command === $command && h.parameter) {
				params.add(h.parameter);
			}
		}
		return Array.from(params);
	});

	const validation = $derived.by(() => {
		if (!$command) return null;
		const trimmed = $parameter.trim();
		if ($command === 'bgp_peer_routes') {
			const { peerIp } = peerParsed;
			if (peerIp && /\s/.test(peerIp)) {
				return { kind: 'error' as const, message: 'Peer IP must not contain spaces' };
			}
			return null;
		}

		if (!trimmed) return null;

		if ($command === 'bgp_community') {
			const parts = trimmed.split(':');
			if (parts.length !== 2 && parts.length !== 3) {
				return { kind: 'error' as const, message: 'Use ASN:VALUE or GLOBAL:LOCAL1:LOCAL2' };
			}
			if (parts.some((p) => !/^\d+$/.test(p))) {
				return { kind: 'error' as const, message: 'All community segments must be numeric' };
			}
			const nums = parts.map((p) => Number(p));
			const max = parts.length === 2 ? 65535 : 4294967295;
			if (nums.some((n) => !Number.isSafeInteger(n) || n < 0 || n > max)) {
				return {
					kind: 'error' as const,
					message:
						parts.length === 2
							? 'Standard community segments must be between 0 and 65535'
							: 'Large community segments must be between 0 and 4294967295'
				};
			}
			return {
				kind: 'info' as const,
				message: parts.length === 3 ? 'Large Community' : 'Standard Community'
			};
		}

		if ($command === 'ping' || $command === 'traceroute' || $command === 'bgp_route') {
			if (/\s/.test(trimmed) || !/^[a-zA-Z0-9.:/_-]+$/.test(trimmed)) {
				return {
					kind: 'error' as const,
					message: 'Enter a single IP address, CIDR prefix, or hostname without spaces'
				};
			}
		}

		return null;
	});

	const mismatchSuggestion = $derived.by(() => {
		const trimmed = $parameter.trim();
		if (!trimmed) return null;
		if (($command === 'ping' || $command === 'traceroute') && /^\d+:\d+(:\d+)?$/.test(trimmed)) {
			return {
				targetCmd: 'bgp_community' as CommandValue,
				reason: 'Looks like a BGP community.',
				label: 'Switch to BGP Community'
			};
		}
		if (
			($command === 'ping' || $command === 'traceroute') &&
			/^[0-9a-fA-F:.]+\/\d+$/.test(trimmed)
		) {
			return {
				targetCmd: 'bgp_route' as CommandValue,
				reason: 'Looks like a CIDR prefix.',
				label: 'Switch to BGP Route'
			};
		}
		if ($command === 'bgp_route' && /^\d+:\d+(:\d+)?$/.test(trimmed)) {
			return {
				targetCmd: 'bgp_community' as CommandValue,
				reason: 'Looks like a BGP community.',
				label: 'Switch to BGP Community'
			};
		}
		return null;
	});

	const hasRequiredParam = $derived.by(() => {
		if (paramOptional) return true;
		if (isPeerRoutes) return !!(peerParsed.peerIp || peerParsed.peerName);
		return $parameter.trim() !== '';
	});

	const filteredCatalog = $derived.by(() => {
		if (!isCommunityCmd) return [];
		return filterCommunityCatalog($communityCatalog, $parameter);
	});

	const hasMultipleCatalogGroups = $derived.by(() => {
		if (filteredCatalog.length < 2) return false;
		const first = communityCatalogGroup(filteredCatalog[0]);
		return filteredCatalog.some((e) => communityCatalogGroup(e) !== first);
	});

	const matchedCatalogEntry = $derived.by(() => {
		if (!isCommunityCmd || validation?.kind !== 'info') return null;
		const trimmed = $parameter.trim();
		return $communityCatalog.find((e) => e.exact && e.patternExample === trimmed) ?? null;
	});

	$effect(() => {
		if (isCommunityCmd) {
			void ensureCommunityCatalog();
		} else {
			commDropdownOpen = false;
		}
	});

	$effect(() => {
		if ($selectedRouters.length === 0) {
			routerPopoverOpen = false;
		}
	});

	$effect(() => {
		void filteredCatalog;
		commActiveIdx = 0;
	});

	function selectCatalogEntry(entry: Pb.CommunityDefinitionEntry) {
		parameter.set(entry.patternExample);
		commDropdownOpen = false;
		paramInputEl?.focus();
	}

	function onParamKeyDown(e: KeyboardEvent) {
		if (!isCommunityCmd || !commDropdownOpen || filteredCatalog.length === 0) return;
		if (e.key === 'ArrowDown') {
			e.preventDefault();
			commActiveIdx = (commActiveIdx + 1) % filteredCatalog.length;
			requestAnimationFrame(() => {
				document
					.getElementById(`lg-comm-opt-${commActiveIdx}`)
					?.scrollIntoView?.({ block: 'nearest' });
			});
		} else if (e.key === 'ArrowUp') {
			e.preventDefault();
			commActiveIdx = (commActiveIdx - 1 + filteredCatalog.length) % filteredCatalog.length;
			requestAnimationFrame(() => {
				document
					.getElementById(`lg-comm-opt-${commActiveIdx}`)
					?.scrollIntoView?.({ block: 'nearest' });
			});
		} else if (e.key === 'Enter' && filteredCatalog[commActiveIdx]) {
			const selected = filteredCatalog[commActiveIdx];
			if ($parameter.trim() !== selected.patternExample) {
				e.preventDefault();
				selectCatalogEntry(selected);
			}
		} else if (e.key === 'Escape') {
			e.preventDefault();
			commDropdownOpen = false;
		}
	}

	const canSubmit = $derived(
		!$isRunning &&
			$selectedRouters.length > 0 &&
			$command !== '' &&
			hasRequiredParam &&
			validation?.kind !== 'error'
	);

	const disabledReason = $derived.by(() => {
		if ($isRunning) return 'Query in progress';
		if ($selectedRouters.length === 0) return 'Select at least one router above';
		if (!$command) return 'Select an action first';
		if (!hasRequiredParam) return 'Enter a required parameter';
		if (validation?.kind === 'error') return validation.message;
		return 'Execute query (Ctrl/Cmd + Enter)';
	});

	function focusActiveParamInput() {
		requestAnimationFrame(() => {
			if ($command === 'bgp_peer_routes') {
				document.getElementById('lg-peer-ip')?.focus();
			} else if (!(COMMANDS_NO_PARAM as readonly string[]).includes($command)) {
				paramInputEl?.focus();
			}
		});
	}

	function selectQuickCommand(cmd: CommandValue) {
		command.set(cmd);
		if (!(COMMANDS_NO_PARAM as readonly string[]).includes(cmd)) {
			requestAnimationFrame(() => {
				if (cmd === 'bgp_peer_routes') {
					document.getElementById('lg-peer-ip')?.focus();
				} else {
					paramInputEl?.focus();
				}
			});
		}
	}

	function expandAndFocus() {
		expandDock();
		focusActiveParamInput();
	}

	async function copyCliCommand() {
		if (!browser || !$command) return;
		const env = getEnv();
		const cli = buildCliCommand({
			instanceUrl: env.PUBLIC_GRPC_URL || window.location.origin,
			routers: $selectedRouters,
			command: $command,
			parameter: $parameter
		});
		try {
			await navigator.clipboard.writeText(cli);
			pushToast({ kind: 'success', title: 'CLI command copied', message: cli, ttl: 2500 });
		} catch (err) {
			console.error('Clipboard write failed:', err);
			pushToast({ kind: 'error', title: 'Could not copy CLI command' });
		}
	}

	function onCmdChange(e: Event) {
		const v = (e.currentTarget as HTMLSelectElement).value as CommandValue | '';
		command.set(v);
	}

	function onParamInput(e: Event) {
		parameter.set((e.currentTarget as HTMLInputElement).value);
	}

	function updatePeerRoutes(
		patch: Partial<{ peerIp: string; queryType: PeerRouteQueryTypeName; peerName: string }>
	) {
		const next = { ...peerParsed, ...patch };
		parameter.set(formatPeerRoutesParam(next.peerIp, next.queryType, next.peerName));
	}

	function scrollToRouter(id: bigint) {
		const el = document.querySelector(`[data-router-id="${id}"]`);
		if (el) el.scrollIntoView({ behavior: 'smooth', block: 'center' });
		routerPopoverOpen = false;
	}

	function scrollToPicker() {
		document
			.getElementById('router-picker-title')
			?.scrollIntoView({ behavior: 'smooth', block: 'start' });
	}

	async function submit(e?: Event) {
		e?.preventDefault();
		if (!canSubmit || !$command) return;
		await run($command, paramOptional ? '' : $parameter.trim());
	}

	async function copyShareLink() {
		if (!browser) return;
		const url = buildShareUrl(window.location.href, {
			routerNames: $selectedRouters.map((r) => r.name),
			cmd: $command,
			param: $parameter
		});
		try {
			await navigator.clipboard.writeText(url);
			pushToast({ kind: 'success', title: 'Shareable link copied', ttl: 2500 });
		} catch (err) {
			console.error('Clipboard write failed:', err);
			pushToast({ kind: 'error', title: 'Could not copy link' });
		}
	}

	function onWindowKeyDown(e: KeyboardEvent) {
		if (e.key === 'Escape' && routerPopoverOpen) {
			routerPopoverOpen = false;
			return;
		}
		if ((e.ctrlKey || e.metaKey) && e.key === 'Enter' && canSubmit) {
			e.preventDefault();
			void submit();
		}
	}

	function onWindowPointerDown(e: PointerEvent) {
		if (!routerPopoverOpen) return;
		if (routerPopoverWrapEl && !routerPopoverWrapEl.contains(e.target as Node)) {
			routerPopoverOpen = false;
		}
	}

	onMount(() => {
		if (!dockEl || typeof ResizeObserver === 'undefined') return;
		const ro = new ResizeObserver((entries) => {
			for (const entry of entries) {
				const h = Math.ceil(entry.contentRect.height);
				dockHeight.set(h);
			}
		});
		ro.observe(dockEl);
		return () => ro.disconnect();
	});
</script>

<svelte:window onkeydown={onWindowKeyDown} onpointerdown={onWindowPointerDown} />

<aside
	bind:this={dockEl}
	class="border-t backdrop-blur-md"
	style="background-color: color-mix(in oklab, var(--color-bg-mantle) 92%, transparent);
	       border-color: var(--color-border);"
	aria-label="Command dock"
>
	{#if isCollapsedInFull}
		<div class="mx-auto flex max-w-7xl items-center gap-2 px-4 py-2 sm:px-6">
			<span class="lg-badge lg-badge-sm shrink-0">
				<RouterIcon size={11} />
				{#if $selectedRouters.length === 1}
					{$selectedRouters[0].name}
				{:else}
					{$selectedRouters.length} routers
				{/if}
			</span>
			<button
				type="button"
				class="flex min-w-0 flex-1 items-center gap-1.5 rounded-md px-2 py-1 text-left text-xs transition-colors hover:bg-(--color-surface)"
				onclick={expandAndFocus}
				title="Expand query bar (⌘K)"
			>
				<span class="shrink-0 font-medium" style="color: var(--color-fg);">
					{currentMeta?.label ?? 'Query'}
				</span>
				{#if $parameter.trim()}
					<span class="truncate font-mono" style="color: var(--color-fg-muted);">
						{$parameter.trim()}
					</span>
				{/if}
				<span class="ml-auto hidden shrink-0 items-center gap-1 sm:inline-flex">
					<span class="text-[11px]" style="color: var(--color-fg-subtle);">Edit</span>
					<kbd class="lg-kbd">⌘K</kbd>
				</span>
			</button>
			{#if $isRunning}
				<button type="button" class="lg-btn lg-btn-outline lg-btn-sm shrink-0" onclick={cancelRun}>
					<Square size={12} />
					<span>Cancel</span>
				</button>
			{:else}
				<button
					type="button"
					class="lg-btn lg-btn-primary lg-btn-sm shrink-0"
					disabled={!canSubmit}
					onclick={() => void submit()}
					title={disabledReason}
				>
					<Play size={13} />
					<span>Execute</span>
				</button>
			{/if}
		</div>
	{:else}
		<div class="mx-auto flex max-w-7xl flex-col gap-2 px-4 py-2 sm:px-6 sm:py-2.5">
			<div class="flex flex-wrap items-center gap-2">
				<div bind:this={routerPopoverWrapEl} class="relative shrink-0">
					{#if $selectedRouters.length === 0}
						<button
							type="button"
							class="lg-chip py-0.5 text-xs"
							onclick={scrollToPicker}
							title="Pick at least one router above to enable execution"
						>
							<RouterIcon size={12} />
							<span>0 routers</span>
						</button>
					{:else}
						<button
							type="button"
							class="lg-chip lg-chip-info py-0.5 text-xs"
							aria-pressed={routerPopoverOpen}
							aria-haspopup="dialog"
							aria-expanded={routerPopoverOpen}
							onclick={() => (routerPopoverOpen = !routerPopoverOpen)}
							title={$selectedRouters.map((r) => r.name).join(', ')}
						>
							<RouterIcon size={12} />
							<span>
								{$selectedRouters.length === 1
									? $selectedRouters[0].name
									: `${$selectedRouters.length} routers`}
							</span>
							<ChevronDown size={11} class="opacity-70" />
						</button>
					{/if}

					{#if routerPopoverOpen && $selectedRouters.length > 0}
						<div
							role="dialog"
							aria-label="Selected routers"
							class="lg-card absolute bottom-full left-0 z-40 mb-1.5 flex w-72 max-w-[calc(100vw-2rem)] flex-col gap-1.5 p-2 shadow-xl"
						>
							<div
								class="flex items-center justify-between border-b px-1 pb-1.5"
								style="border-color: var(--color-border);"
							>
								<span
									class="text-[11px] font-semibold tracking-wide uppercase"
									style="color: var(--color-fg-muted);"
								>
									Selected ({$selectedRouters.length})
								</span>
								{#if $selectedRouters.length > 1}
									<button
										type="button"
										class="lg-btn lg-btn-ghost lg-btn-xs"
										onclick={() => {
											clearSelection();
											routerPopoverOpen = false;
										}}
									>
										Clear all
									</button>
								{/if}
							</div>
							<ul class="flex max-h-56 flex-col gap-0.5 overflow-y-auto">
								{#each $selectedRouters as r (r.id)}
									<li class="flex items-center gap-1 rounded-md hover:bg-(--color-surface)">
										<button
											type="button"
											class="flex min-w-0 flex-1 items-center justify-between gap-2 px-2 py-1 text-left text-xs"
											onclick={() => scrollToRouter(r.id)}
											title={`Scroll to ${r.name}`}
										>
											<span class="truncate font-medium">{r.name}</span>
											{#if r.location}
												<span
													class="shrink-0 text-[10px] capitalize"
													style="color: var(--color-fg-subtle);"
												>
													{r.location}
												</span>
											{/if}
										</button>
										<button
											type="button"
											class="lg-btn lg-btn-ghost lg-btn-icon-sm shrink-0"
											onclick={() => toggleSelection(r.id)}
											aria-label={`Deselect ${r.name}`}
											title={`Deselect ${r.name}`}
										>
											<X size={12} />
										</button>
									</li>
								{/each}
							</ul>
						</div>
					{/if}
				</div>

				<div
					class="lg-segmented hidden max-w-full overflow-x-auto sm:inline-flex"
					style="scrollbar-width: none;"
					role="group"
					aria-label="Quick actions"
				>
					{#each NET_COMMANDS as opt (opt.value)}
						{@const active = $command === opt.value}
						<button
							type="button"
							data-lg-action-pill
							class="lg-segmented-btn shrink-0"
							aria-pressed={active}
							onclick={() => selectQuickCommand(opt.value)}
						>
							{SHORT_LABEL[opt.value]}
						</button>
					{/each}
					<span
						class="mx-1 h-3.5 w-px shrink-0"
						style="background-color: var(--color-border);"
						aria-hidden="true"
					></span>
					<span
						class="px-1.5 text-[10px] font-semibold tracking-wider uppercase select-none"
						style="color: var(--color-fg-subtle);"
						aria-hidden="true"
					>
						BGP
					</span>
					{#each BGP_COMMANDS as opt (opt.value)}
						{@const active = $command === opt.value}
						<button
							type="button"
							data-lg-action-pill
							class="lg-segmented-btn shrink-0"
							aria-pressed={active}
							aria-label={opt.label}
							title={opt.label}
							onclick={() => selectQuickCommand(opt.value)}
						>
							{SHORT_LABEL[opt.value]}
						</button>
					{/each}
				</div>

				<div class="ml-auto flex items-center gap-1.5">
					{#if $sheetState === 'hidden' && $hasRun}
						<button type="button" class="lg-btn lg-btn-ghost lg-btn-xs" onclick={toggleSheet}>
							<ChevronUp size={12} />
							Last results
						</button>
					{/if}
					{#if $sheetState === 'full'}
						<button
							type="button"
							class="lg-btn lg-btn-ghost lg-btn-icon-sm"
							onclick={collapseDock}
							aria-label="Collapse command dock"
							title="Minimize command dock"
						>
							<ChevronDown size={14} />
						</button>
					{/if}
				</div>
			</div>

			<form
				class="flex flex-col gap-2 sm:flex-row sm:items-center"
				onsubmit={submit}
				aria-label="Looking glass query"
			>
				<div class="flex flex-col gap-1 sm:hidden">
					<label for="lg-cmd" class="sr-only">Action</label>
					<select id="lg-cmd" class="lg-input py-2" value={$command} onchange={onCmdChange}>
						<option value="" disabled>Select an action…</option>
						{#each COMMANDS as opt (opt.value)}
							<option value={opt.value}>{opt.label}</option>
						{/each}
					</select>
				</div>

				{#if isPeerRoutes}
					<div class="flex flex-1 flex-wrap items-center gap-2">
						<div class="flex min-w-[10rem] flex-1 flex-col">
							<label for="lg-peer-ip" class="sr-only">Peer IP</label>
							<input
								id="lg-peer-ip"
								type="text"
								class="lg-input h-9 py-1.5 font-mono"
								placeholder="Peer IP (e.g. 192.0.2.1)"
								value={peerParsed.peerIp}
								oninput={(e) => updatePeerRoutes({ peerIp: e.currentTarget.value })}
								autocomplete="off"
								autocapitalize="off"
								autocorrect="off"
								spellcheck="false"
							/>
						</div>
						<div class="flex min-w-[9rem] flex-1 flex-col">
							<label for="lg-peer-name" class="sr-only">Peer Name</label>
							<input
								id="lg-peer-name"
								type="text"
								class="lg-input h-9 py-1.5 font-mono"
								placeholder="Peer name (optional)"
								value={peerParsed.peerName}
								oninput={(e) => updatePeerRoutes({ peerName: e.currentTarget.value })}
								autocomplete="off"
								autocapitalize="off"
								autocorrect="off"
								spellcheck="false"
							/>
						</div>
						<div class="flex w-32 flex-col">
							<label for="lg-peer-type" class="sr-only">RIB</label>
							<select
								id="lg-peer-type"
								class="lg-input h-9 py-1.5"
								value={peerParsed.queryType}
								onchange={(e) =>
									updatePeerRoutes({
										queryType: e.currentTarget.value as PeerRouteQueryTypeName
									})}
							>
								<option value="received">received</option>
								<option value="accepted">accepted</option>
								<option value="rejected">rejected</option>
								<option value="advertised">advertised</option>
							</select>
						</div>
						<div class="flex items-center gap-1.5">
							<button
								type="button"
								class="lg-btn lg-btn-outline lg-btn-icon shrink-0"
								onclick={copyCliCommand}
								disabled={!$command}
								aria-label="Copy CLI command"
								title="Copy equivalent lg-cli command"
							>
								<Terminal size={15} />
							</button>
							<button
								type="button"
								class="lg-btn lg-btn-outline lg-btn-icon shrink-0"
								onclick={copyShareLink}
								aria-label="Copy shareable link"
								title="Copy shareable link"
							>
								<Share2 size={15} />
							</button>
							{#if $isRunning}
								<button
									type="button"
									class="lg-btn lg-btn-outline h-9 shrink-0 px-4"
									onclick={cancelRun}
								>
									<Square size={14} />
									<span>Cancel</span>
								</button>
							{:else}
								<button
									type="submit"
									class="lg-btn lg-btn-primary h-9 shrink-0 px-4 sm:px-5"
									disabled={!canSubmit}
									title={disabledReason}
								>
									<Play size={15} />
									<span>Execute</span>
									<kbd
										class="hidden rounded px-1 py-0.5 font-mono text-[10px] opacity-75 sm:inline-flex"
										style="background-color: color-mix(in oklab, var(--color-on-accent) 18%, transparent);"
										aria-hidden="true"
									>
										⌘↵
									</kbd>
								</button>
							{/if}
						</div>
					</div>
				{:else}
					<div class="flex flex-1 items-center gap-2">
						<div class="flex min-w-0 flex-1 flex-col">
							<label for="lg-param" class="sr-only">Parameter</label>
							<div
								bind:this={paramContainerEl}
								class="relative"
								onfocusout={(e) => {
									const rel = e.relatedTarget as Node | null;
									if (!rel || !paramContainerEl?.contains(rel)) {
										commDropdownOpen = false;
									}
								}}
							>
								<ChevronRight
									size={14}
									class="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 opacity-55"
								/>
								<input
									bind:this={paramInputEl}
									id="lg-param"
									type="text"
									class="lg-input h-9 py-1.5 pl-8 font-mono disabled:cursor-not-allowed disabled:border-dashed disabled:bg-transparent disabled:opacity-60 {isCommunityCmd &&
									validation?.kind === 'info'
										? 'pr-40'
										: 'pr-8'}"
									{placeholder}
									value={paramOptional ? '' : $parameter}
									disabled={paramOptional}
									role={isCommunityCmd ? 'combobox' : undefined}
									aria-expanded={isCommunityCmd
										? commDropdownOpen && filteredCatalog.length > 0
										: undefined}
									aria-controls={isCommunityCmd ? 'lg-comm-listbox' : undefined}
									aria-activedescendant={isCommunityCmd &&
									commDropdownOpen &&
									filteredCatalog[commActiveIdx]
										? `lg-comm-opt-${commActiveIdx}`
										: undefined}
									aria-autocomplete={isCommunityCmd ? 'list' : undefined}
									oninput={(e) => {
										onParamInput(e);
										if (isCommunityCmd) commDropdownOpen = true;
									}}
									onfocus={() => {
										if (isCommunityCmd) commDropdownOpen = true;
									}}
									onkeydown={onParamKeyDown}
									autocomplete="off"
									autocapitalize="off"
									autocorrect="off"
									spellcheck="false"
									inputmode="text"
									list={isCommunityCmd ? undefined : 'lg-param-history'}
								/>
								<div class="absolute top-1/2 right-2 flex -translate-y-1/2 items-center gap-1">
									{#if isCommunityCmd && validation?.kind === 'info'}
										<span class="lg-badge lg-badge-info lg-badge-sm hidden sm:inline-flex">
											{validation.message}
										</span>
									{/if}
									{#if !paramOptional && $parameter.length > 0}
										<button
											type="button"
											class="flex h-6 w-6 items-center justify-center rounded hover:bg-(--color-surface)"
											style="color: var(--color-fg-subtle);"
											aria-label="Clear parameter"
											title="Clear parameter"
											onclick={() => {
												parameter.set('');
												paramInputEl?.focus();
											}}
										>
											<X size={13} />
										</button>
									{/if}
								</div>
								{#if !isCommunityCmd}
									<datalist id="lg-param-history">
										{#each paramHistory as p (p)}
											<option value={p}></option>
										{/each}
									</datalist>
								{/if}
								{#if isCommunityCmd && commDropdownOpen && filteredCatalog.length > 0}
									<ul
										id="lg-comm-listbox"
										role="listbox"
										aria-label="Community suggestions"
										class="lg-card absolute right-0 bottom-full left-0 z-40 mb-1.5 max-h-60 overflow-y-auto p-1 shadow-lg"
									>
										{#each filteredCatalog as entry, ei (`${entry.patternExample}-${ei}`)}
											{@const cat = communityCategoryLabel(entry.category)}
											{@const group = communityCatalogGroup(entry)}
											{@const src = communitySourceLabel(entry.sourceKind)}
											{#if hasMultipleCatalogGroups && (ei === 0 || group !== communityCatalogGroup(filteredCatalog[ei - 1]))}
												<li
													role="presentation"
													class="px-2.5 pt-1.5 pb-0.5 text-[10px] font-semibold tracking-wide uppercase"
													style="color: var(--color-fg-subtle);"
												>
													{communityCatalogGroupLabel(group)}
												</li>
											{/if}
											<li
												id={`lg-comm-opt-${ei}`}
												role="option"
												aria-selected={ei === commActiveIdx}
											>
												<button
													type="button"
													class="flex w-full items-center justify-between gap-2 rounded-md px-2.5 py-1.5 text-left text-xs transition-colors"
													style:background-color={ei === commActiveIdx
														? 'var(--color-surface)'
														: 'transparent'}
													onmousedown={(e) => {
														e.preventDefault();
														selectCatalogEntry(entry);
													}}
												>
													<div class="min-w-0 flex-1">
														<div class="flex items-center gap-1.5">
															<span class="truncate font-semibold">
																{entry.displayLabel || entry.name}
															</span>
															{#if cat}
																<span
																	class="lg-badge lg-badge-sm"
																	class:lg-badge-warning={entry.category ===
																		Pb.CommunityCategory.ACTION}
																	class:lg-badge-info={entry.category ===
																		Pb.CommunityCategory.INFORMATIONAL}
																>
																	{cat}
																</span>
															{/if}
															{#if src}
																<span class="text-[10px]" style="color: var(--color-fg-subtle);">
																	{src}
																</span>
															{/if}
														</div>
														{#if entry.description}
															<div
																class="truncate text-[11px]"
																style="color: var(--color-fg-subtle);"
															>
																{entry.description}
															</div>
														{/if}
													</div>
													<span
														class="shrink-0 font-mono text-[11px]"
														style="color: var(--color-fg-muted);"
													>
														{entry.patternExample}
													</span>
												</button>
											</li>
										{/each}
									</ul>
								{/if}
							</div>
						</div>

						<button
							type="button"
							class="lg-btn lg-btn-outline lg-btn-icon shrink-0"
							onclick={copyCliCommand}
							disabled={!$command}
							aria-label="Copy CLI command"
							title="Copy equivalent lg-cli command"
						>
							<Terminal size={15} />
						</button>

						<button
							type="button"
							class="lg-btn lg-btn-outline lg-btn-icon shrink-0"
							onclick={copyShareLink}
							aria-label="Copy shareable link"
							title="Copy shareable link"
						>
							<Share2 size={15} />
						</button>

						{#if $isRunning}
							<button
								type="button"
								class="lg-btn lg-btn-outline h-9 shrink-0 px-4"
								onclick={cancelRun}
							>
								<Square size={14} />
								<span>Cancel</span>
							</button>
						{:else}
							<button
								type="submit"
								class="lg-btn lg-btn-primary h-9 shrink-0 px-4 sm:px-5"
								disabled={!canSubmit}
								title={disabledReason}
							>
								<Play size={15} />
								<span>Execute</span>
								<kbd
									class="hidden rounded px-1 py-0.5 font-mono text-[10px] opacity-75 sm:inline-flex"
									style="background-color: color-mix(in oklab, var(--color-on-accent) 18%, transparent);"
									aria-hidden="true"
								>
									⌘↵
								</kbd>
							</button>
						{/if}
					</div>
				{/if}
			</form>

			{#if validation?.kind === 'error'}
				<p
					class="flex flex-wrap items-center gap-1.5 text-xs"
					style="color: var(--color-danger);"
					aria-live="polite"
				>
					<CircleAlert size={12} />
					<span>{validation.message}</span>
				</p>
			{:else if isCommunityCmd && matchedCatalogEntry}
				{@const cat = communityCategoryLabel(matchedCatalogEntry.category)}
				<p
					class="flex flex-wrap items-center gap-1.5 text-xs"
					style="color: var(--color-fg-muted);"
					aria-live="polite"
				>
					{#if cat}
						<span
							class="lg-badge lg-badge-sm"
							class:lg-badge-warning={matchedCatalogEntry.category === Pb.CommunityCategory.ACTION}
							class:lg-badge-info={matchedCatalogEntry.category ===
								Pb.CommunityCategory.INFORMATIONAL}
						>
							{cat}
						</span>
					{/if}
					<span class="font-semibold" style="color: var(--color-fg);">
						{matchedCatalogEntry.displayLabel || matchedCatalogEntry.name}
					</span>
					{#if matchedCatalogEntry.description}
						<span class="truncate" style="color: var(--color-fg-subtle);">
							— {matchedCatalogEntry.description}
						</span>
					{/if}
				</p>
			{:else if mismatchSuggestion}
				<div
					class="flex flex-wrap items-center gap-2 text-xs"
					style="color: var(--color-fg-muted);"
					aria-live="polite"
				>
					<span>{mismatchSuggestion.reason}</span>
					<button
						type="button"
						class="lg-btn lg-btn-outline lg-btn-xs"
						onclick={() => selectQuickCommand(mismatchSuggestion.targetCmd)}
					>
						{mismatchSuggestion.label}
					</button>
				</div>
			{/if}
		</div>
	{/if}
</aside>
