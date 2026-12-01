import type { ReactNode } from 'react';

type Props = {
    children: ReactNode;
    type?: 'button' | 'submit';
    disabled?: boolean;
    onClick?: () => void;
};

export default function PrimaryButton({ children, type = 'button', disabled, onClick }: Props) {
    return (
        <button
            type={type}
            disabled={disabled}
            onClick={onClick}
            className="cursor-pointer rounded-md bg-rail-yellow px-5 py-2 font-semibold text-foreground hover:bg-yellow-400 disabled:cursor-not-allowed disabled:opacity-60"
        >
            {children}
        </button>
    );
}
