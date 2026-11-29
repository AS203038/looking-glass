import type { Pb } from '$lib/grpc';

export interface HopRttSample {
	rttMs: number;
	annotations: string[];
}

export interface HopBranch {
	ip: string;
	hostname: string;
	asn: number;
	mplsLabels: Pb.MPLSLabel[];
	mtu: number;
	rtts: HopRttSample[];
	avgRttMs: number;
}

export interface GroupedHop {
	branches: HopBranch[];
	lostCount: number;
	allTimedOut: boolean;
	hopMtu: number;
}

const ANNOTATION_LABELS: Record<string, string> = {
	'!H': 'Host unreachable',
	'!N': 'Network unreachable',
	'!P': 'Protocol unreachable',
	'!X': 'Communication administratively prohibited',
	'!A': 'Administratively prohibited',
	'!S': 'Source route failed',
	'!F': 'Fragmentation needed',
	'!U': 'Precedence cutoff / unreachable'
};

export function annotationTooltip(flag: string): string {
	return ANNOTATION_LABELS[flag.toUpperCase()] ?? `ICMP flag ${flag}`;
}

export function formatMplsShort(labels: readonly Pb.MPLSLabel[]): string {
	return labels.map((l) => String(l.label)).join(' → ');
}

export function formatMplsDetail(labels: readonly Pb.MPLSLabel[]): string {
	return labels
		.map((l) => `L=${l.label} E=${l.exp} S=${l.bottomOfStack ? 1 : 0} T=${l.ttl}`)
		.join(' / ');
}

export function formatMplsWire(labels: readonly Pb.MPLSLabel[]): string {
	if (labels.length === 0) return '';
	const parts = labels.map(
		(l) => `L=${l.label},E=${l.exp},S=${l.bottomOfStack ? 1 : 0},T=${l.ttl}`
	);
	return `<MPLS:${parts.join('/')}>`;
}

export function isProbeReply(p: Pb.TracerouteProbe): boolean {
	return Boolean(p.ip || p.hostname || p.rttMs > 0);
}

/**
 * Resolves bare-RTT subsequent probes onto their preceding responder and
 * groups replied probes by unique responder identity (`ip|hostname|asn|mpls`)
 * while counting lost probes separately.
 */
export function groupHopBranches(probes: readonly Pb.TracerouteProbe[]): GroupedHop {
	const branches: HopBranch[] = [];
	const byKey = new Map<string, HopBranch>();
	let lostCount = 0;
	let hopMtu = 0;

	let lastIP = '';
	let lastHostname = '';
	let lastASN = 0;
	let lastMPLS: Pb.MPLSLabel[] = [];

	for (const p of probes) {
		if (!isProbeReply(p)) {
			lostCount++;
			if (p.mtu > 0 && hopMtu === 0) {
				hopMtu = p.mtu;
			}
			continue;
		}
		if (p.mtu > 0 && hopMtu === 0) {
			hopMtu = p.mtu;
		}

		let ip = p.ip;
		let hostname = p.hostname;
		let asn = p.asn;
		let mplsLabels = p.mplsLabels;

		if (!ip && !hostname) {
			ip = lastIP;
			hostname = lastHostname;
			if (asn === 0) asn = lastASN;
			if (mplsLabels.length === 0) mplsLabels = lastMPLS;
		} else {
			lastIP = ip;
			lastHostname = hostname;
			lastASN = asn;
			lastMPLS = mplsLabels;
		}

		const mplsKey = formatMplsWire(mplsLabels);
		const key = `${ip}|${hostname}|${asn}|${mplsKey}`;
		const sample: HopRttSample = {
			rttMs: p.rttMs,
			annotations: [...p.annotations]
		};

		const existing = byKey.get(key);
		if (existing) {
			existing.rtts.push(sample);
			if (existing.mtu === 0 && p.mtu > 0) {
				existing.mtu = p.mtu;
			}
		} else {
			const branch: HopBranch = {
				ip,
				hostname,
				asn,
				mplsLabels: [...mplsLabels],
				mtu: p.mtu,
				rtts: [sample],
				avgRttMs: p.rttMs
			};
			byKey.set(key, branch);
			branches.push(branch);
		}
	}

	for (const b of branches) {
		const sum = b.rtts.reduce((acc, s) => acc + s.rttMs, 0);
		b.avgRttMs = b.rtts.length > 0 ? sum / b.rtts.length : 0;
	}

	return {
		branches,
		lostCount,
		allTimedOut: branches.length === 0,
		hopMtu
	};
}

/** Splits trailing runs of at least `minRun` all-timeout hops so dead tails can collapse cleanly. */
export function splitTrailingTimeouts(
	hops: readonly Pb.TracerouteHop[],
	minRun = 3
): { visibleHops: Pb.TracerouteHop[]; trailingTimeouts: Pb.TracerouteHop[] } {
	let cut = hops.length;
	while (cut > 0) {
		const g = groupHopBranches(hops[cut - 1].probes);
		if (!g.allTimedOut) break;
		cut--;
	}
	const runLen = hops.length - cut;
	if (runLen >= minRun) {
		return {
			visibleHops: hops.slice(0, cut),
			trailingTimeouts: hops.slice(cut)
		};
	}
	return {
		visibleHops: [...hops],
		trailingTimeouts: []
	};
}

export function traceMaxRtt(hops: readonly Pb.TracerouteHop[]): number {
	let max = 1;
	for (const h of hops) {
		for (const p of h.probes) {
			if (p.rttMs > max) max = p.rttMs;
		}
	}
	return max;
}

export function hasAnyMpls(hops: readonly Pb.TracerouteHop[]): boolean {
	for (const h of hops) {
		for (const p of h.probes) {
			if (p.mplsLabels.length > 0) return true;
		}
	}
	return false;
}

export function respondingHopCount(hops: readonly Pb.TracerouteHop[]): number {
	let count = 0;
	for (const h of hops) {
		if (!groupHopBranches(h.probes).allTimedOut) count++;
	}
	return count;
}
