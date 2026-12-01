import type { ReactNode, RefObject } from 'react';
import PrimaryButton from './PrimaryButton';

type Props = {
    dialogRef: RefObject<HTMLDialogElement | null>;
    onClose: () => void;
    onConfirm: () => void;
    children: ReactNode;
};

export default function ConfirmationDialog({ dialogRef, onClose, onConfirm, children }: Props) {
    return (
        <dialog
            ref={dialogRef}
            onClose={onClose}
            title="Are you sure?"
            className="m-auto w-11/12 max-w-md rounded-lg border border-slate-300 bg-white p-6 text-foreground backdrop:bg-black/40"
        >
            <h2 className="text-xl font-bold text-rail-blue">Are you sure?</h2>
            <p className="mt-3 text-sm">{children}</p>
            <div className="mt-6 flex flex-wrap justify-between gap-3">
                <button
                    type="button"
                    onClick={() => dialogRef.current?.close()}
                    className="cursor-pointer rounded-md border border-slate-300 px-5 py-2 font-semibold hover:bg-background"
                >
                    Go back
                </button>
                <PrimaryButton onClick={onConfirm}>I'm sure</PrimaryButton>
            </div>
        </dialog>
    );
}
