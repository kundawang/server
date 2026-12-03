import Button from '@mui/material/Button';
import Grid from '@mui/material/Grid';
import Typography from '@mui/material/Typography';
import axios from 'axios';
import React from 'react';
import {observer} from 'mobx-react-lite';
import {runInAction} from 'mobx';
import {useNavigate, useSearchParams} from 'react-router';
import * as config from '../config';
import Container from '../common/Container';
import DefaultPage from '../common/DefaultPage';
import LoadingSpinner from '../common/LoadingSpinner';
import {useStores} from '../stores';
import {ICurrentUser, IOIDCLinkInfo} from '../types';

const linkPath = '/oidc/link';
const withState = (path: string, state: string | null): string =>
    state === null ? path : `${path}?state=${encodeURIComponent(state)}`;

// OIDCLink asks the owner of a local account to confirm that an OIDC identity
// may be linked to their account. It is shown after an OIDC login whose
// username matched an existing local account.
const OIDCLink = observer(() => {
    const {currentUser} = useStores();
    const navigate = useNavigate();
    const [searchParams] = useSearchParams();
    const state = searchParams.get('state');
    const [info, setInfo] = React.useState<IOIDCLinkInfo | null>(null);
    const [error, setError] = React.useState<string | null>(null);
    const [busy, setBusy] = React.useState(false);

    React.useEffect(() => {
        if (currentUser.authenticating) {
            return;
        }
        if (!currentUser.loggedIn) {
            // The pending link is bound to a logged-in session. Log in as the
            // owner of the local account, then return to this page. The pending
            // link stays valid for a short time.
            navigate('/login?next=' + encodeURIComponent(withState(linkPath, state)));
            return;
        }
        const params = state === null ? undefined : {params: {state}};
        axios
            .get(config.get('url') + 'auth/oidc/link/info', params)
            .then((resp) => setInfo(resp.data))
            .catch(() => setError('The OIDC link request could not be found or has expired.'));
    }, [currentUser.authenticating, currentUser.loggedIn, state]);

    const confirm = async () => {
        setBusy(true);
        try {
            const params = state === null ? undefined : {params: {state}};
            const resp = await axios.post<ICurrentUser>(
                config.get('url') + 'auth/oidc/link/confirm',
                undefined,
                params
            );
            runInAction(() => {
                currentUser.user = resp.data;
                currentUser.loggedIn = true;
                currentUser.authenticating = false;
            });
            navigate('/');
        } catch {
            setError('The OIDC link could not be confirmed.');
            setBusy(false);
        }
    };

    const cancel = async () => {
        const params = state === null ? undefined : {params: {state}};
        await axios.delete(config.get('url') + 'auth/oidc/link', params).catch(() => undefined);
        // The owner's local session is left untouched; the OIDC identity is not
        // linked and no session is created for it. Clear the OIDC login state
        // that is still in the URL.
        navigate('/');
    };

    if (info === null && error === null) {
        return <LoadingSpinner />;
    }

    return (
        <DefaultPage title="Confirm OIDC account link" maxWidth={500}>
            <Grid size={{xs: 12}}>
                <Container>
                    {error !== null && <Typography color="error">{error}</Typography>}
                    {info !== null && (
                        <>
                            <Typography sx={{mb: 2}}>
                                An OIDC login for the identity <b>{info.oidcId}</b> requests to be
                                linked to your local account <b>{info.localUser.name}</b>.
                            </Typography>
                            <Typography sx={{mb: 2}}>
                                Only continue if you started this login. After linking, this OIDC
                                identity can sign in as your account.
                            </Typography>
                            <Button
                                id="oidc-link-confirm"
                                variant="contained"
                                color="primary"
                                disabled={busy}
                                onClick={confirm}
                                style={{marginRight: 10}}>
                                Link account
                            </Button>
                            <Button
                                id="oidc-link-cancel"
                                variant="outlined"
                                disabled={busy}
                                onClick={cancel}>
                                Cancel
                            </Button>
                        </>
                    )}
                </Container>
            </Grid>
        </DefaultPage>
    );
});

export default OIDCLink;
