import React, {useEffect, useState} from 'react';
import Box from '@mui/material/Box';
import Button from '@mui/material/Button';
import CircularProgress from '@mui/material/CircularProgress';
import Dialog from '@mui/material/Dialog';
import DialogActions from '@mui/material/DialogActions';
import DialogContent from '@mui/material/DialogContent';
import DialogContentText from '@mui/material/DialogContentText';
import DialogTitle from '@mui/material/DialogTitle';
import IconButton from '@mui/material/IconButton';
import Typography from '@mui/material/Typography';
import ContentCopy from '@mui/icons-material/FileCopyOutlined';
import OpenInNew from '@mui/icons-material/OpenInNew';
import Campaign from '@mui/icons-material/Campaign';

import {IApplication, IPublicBoardStatus} from '../types';
import {useStores} from '../stores';
import {copyToClipboard} from '../clipboard';
import ConfirmDialog from '../common/ConfirmDialog';

interface IProps {
    app: IApplication;
    fClose: VoidFunction;
}

type ConfirmAction = 'rotate' | 'revoke' | null;

export const PublicBoardDialog = ({app, fClose}: IProps) => {
    const {appStore, snackManager} = useStores();
    const [status, setStatus] = useState<IPublicBoardStatus | null>(null);
    const [loading, setLoading] = useState<boolean>(true);
    const [busy, setBusy] = useState<boolean>(false);
    const [error, setError] = useState<string>('');
    const [confirm, setConfirm] = useState<ConfirmAction>(null);

    const absoluteUrl = status?.url ? window.location.origin + status.url : '';

    const load = async () => {
        setLoading(true);
        setError('');
        try {
            setStatus(await appStore.getBoard(app.id));
        } catch {
            setError('Could not load the public board status.');
        } finally {
            setLoading(false);
        }
    };

    useEffect(() => {
        void load();
    }, [app.id]);

    const publish = async () => {
        setBusy(true);
        setError('');
        try {
            setStatus(await appStore.publishBoard(app.id));
        } catch {
            setError('Could not publish the public board.');
        } finally {
            setBusy(false);
        }
    };

    const rotate = async () => {
        setBusy(true);
        setError('');
        try {
            setStatus(await appStore.rotateBoard(app.id));
        } catch {
            setError('Could not rotate the board address.');
        } finally {
            setBusy(false);
        }
    };

    const revoke = async () => {
        setBusy(true);
        setError('');
        try {
            await appStore.revokeBoard(app.id);
            setStatus({published: false});
        } catch {
            setError('Could not revoke the public board.');
        } finally {
            setBusy(false);
        }
    };

    const copyUrl = () => {
        copyToClipboard(absoluteUrl).then(
            () => snackManager.snack('Board address copied to clipboard'),
            () => snackManager.snack('Cannot access the clipboard.')
        );
    };

    return (
        <>
            <Dialog open={true} onClose={fClose} maxWidth="sm" fullWidth id="public-board-dialog">
                <DialogTitle id="public-board-dialog-title">
                    <Box sx={{display: 'flex', alignItems: 'center', gap: 1}}>
                        <Campaign />
                        <span>Public board · {app.name}</span>
                    </Box>
                </DialogTitle>
                <DialogContent>
                    {loading ? (
                        <Box sx={{display: 'flex', justifyContent: 'center', py: 4}}>
                            <CircularProgress />
                        </Box>
                    ) : (
                        <>
                            <DialogContentText>
                                Publish a read-only, anonymous dashboard address for the duty-room
                                screen. Anyone with the address can only read this
                                application&apos;s public message history and live stream. The
                                address is a narrow capability &mdash; it is not the application or
                                client token and cannot access other applications, user settings,
                                tokens or message extras.
                            </DialogContentText>
                            {error && (
                                <Typography color="error" variant="body2" sx={{mt: 1}}>
                                    {error}
                                </Typography>
                            )}
                            {status?.published && absoluteUrl ? (
                                <Box sx={{mt: 2}}>
                                    <Typography variant="subtitle2" gutterBottom>
                                        Published read-only address
                                    </Typography>
                                    <Box
                                        sx={{
                                            display: 'flex',
                                            alignItems: 'center',
                                            gap: 0.5,
                                            border: '1px solid',
                                            borderColor: 'divider',
                                            borderRadius: 1,
                                            px: 1,
                                            py: 0.5,
                                        }}>
                                        <Box
                                            sx={{
                                                flex: 1,
                                                fontFamily: 'monospace',
                                                fontSize: 13,
                                                wordBreak: 'break-all',
                                            }}>
                                            {absoluteUrl}
                                        </Box>
                                        <IconButton
                                            size="small"
                                            onClick={copyUrl}
                                            title="Copy address"
                                            aria-label="Copy board address">
                                            <ContentCopy fontSize="small" />
                                        </IconButton>
                                        <IconButton
                                            size="small"
                                            href={absoluteUrl}
                                            target="_blank"
                                            rel="noopener noreferrer"
                                            title="Open board"
                                            aria-label="Open public board">
                                            <OpenInNew fontSize="small" />
                                        </IconButton>
                                    </Box>
                                    <Typography variant="body2" color="text.secondary" sx={{mt: 1}}>
                                        Rotating the address invalidates the old link and
                                        immediately closes every connected live stream. Revoking
                                        removes the board and makes the application private again.
                                    </Typography>
                                    <Box sx={{mt: 2, display: 'flex', gap: 1, flexWrap: 'wrap'}}>
                                        <Button
                                            color="warning"
                                            variant="outlined"
                                            disabled={busy}
                                            onClick={() => setConfirm('rotate')}>
                                            Rotate address
                                        </Button>
                                        <Button
                                            color="error"
                                            variant="outlined"
                                            disabled={busy}
                                            onClick={() => setConfirm('revoke')}>
                                            Revoke board
                                        </Button>
                                    </Box>
                                </Box>
                            ) : (
                                <Box sx={{mt: 2}}>
                                    <Typography variant="body2" color="text.secondary">
                                        This application is private by default. Publish a board to
                                        get a shareable read-only address for the screen.
                                    </Typography>
                                    <Button
                                        variant="contained"
                                        color="primary"
                                        sx={{mt: 2}}
                                        disabled={busy}
                                        onClick={publish}>
                                        {busy ? (
                                            <CircularProgress size={20} />
                                        ) : (
                                            'Publish public board'
                                        )}
                                    </Button>
                                </Box>
                            )}
                        </>
                    )}
                </DialogContent>
                <DialogActions>
                    <Button onClick={fClose}>Close</Button>
                </DialogActions>
            </Dialog>
            {confirm === 'rotate' && (
                <ConfirmDialog
                    title="Rotate public board address?"
                    text={
                        'A new address will be generated for ' +
                        app.name +
                        '. The old link and all connected board streams stop working immediately.'
                    }
                    fClose={() => setConfirm(null)}
                    fOnSubmit={() => {
                        void rotate();
                    }}
                />
            )}
            {confirm === 'revoke' && (
                <ConfirmDialog
                    title="Revoke public board?"
                    text={
                        'The board address for ' +
                        app.name +
                        ' will stop working and all connected streams will be closed immediately. The application becomes private.'
                    }
                    fClose={() => setConfirm(null)}
                    fOnSubmit={() => {
                        void revoke();
                    }}
                />
            )}
        </>
    );
};
