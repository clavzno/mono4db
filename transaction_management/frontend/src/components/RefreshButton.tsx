import { RefreshCw } from 'lucide-react';

type Props = {
    label?: string;
    onRefresh: () => void;
    isRefreshing: boolean;
};

export default function RefreshButton({ label = "Refresh", onRefresh, isRefreshing }: Props) {
    return (
        <button
            type="button"
            onClick={onRefresh}
            disabled={isRefreshing}
            className="flex cursor-pointer items-center gap-2 rounded-md border border-slate-300 px-3 py-2 text-sm font-semibold text-rail-blue hover:bg-background disabled:cursor-not-allowed disabled:opacity-60"
        >
            <RefreshCw size={16} />
            {isRefreshing ? "Refreshing..." : label}
        </button>
    );
}
