import Grid from '@mui/material/Grid';
import ToggleButton from '@mui/material/ToggleButton';
import ToggleButtonGroup from '@mui/material/ToggleButtonGroup';
import Typography from '@mui/material/Typography';
import React from 'react';
import {useParams, useSearchParams} from 'react-router';
import DefaultPage from '../common/DefaultPage';
import Button from '@mui/material/Button';
import Message from './Message';
import {observer} from 'mobx-react-lite';
import {IMessage} from '../types';
import ConfirmDialog from '../common/ConfirmDialog';
import LoadingSpinner from '../common/LoadingSpinner';
import {useStores} from '../stores';
import {Virtuoso} from 'react-virtuoso';
import {PushMessageDialog} from './PushMessageDialog';
import {enqueueSnackbar} from 'notistack';

const UndoAutoHideMs = 5000;

const AllMessages = -1;

const Messages = observer(() => {
    const {id} = useParams<{id: string}>();
    const appId = id == null ? AllMessages : parseInt(id as string, 10);
    // the search params keep the inbox/archive selection on refresh and navigation
    const [searchParams, setSearchParams] = useSearchParams();
    const archived = searchParams.get('view') === 'archive';

    const [deleteAll, setDeleteAll] = React.useState(false);
    const [pushMessageOpen, setPushMessageOpen] = React.useState(false);
    const [isLoadingMore, setLoadingMore] = React.useState(false);
    const {messagesStore, appStore} = useStores();
    const messages = messagesStore.get(appId, archived);
    const hasMore = messagesStore.canLoadMore(appId, archived);
    const name = appStore.getName(appId);
    const hasMessages = messages.length !== 0;
    const expandedState = React.useRef<Record<number, boolean>>({});
    const app = appId === AllMessages ? undefined : appStore.getByIDOrUndefined(appId);

    const deleteMessage = (message: IMessage) => {
        const key = enqueueSnackbar({
            message: 'Message deleted',
            variant: 'info',
            action: () => (
                <Button
                    color="inherit"
                    size="small"
                    onClick={() => messagesStore.cancelPendingDelete(message)}>
                    Undo
                </Button>
            ),
            disableWindowBlurListener: true,
            transitionDuration: {enter: 0, exit: 0},
            autoHideDuration: UndoAutoHideMs,
            onExited: () => messagesStore.removeSingle(message),
        });
        messagesStore.addPendingDelete({message, key});
    };

    const archiveMessage = (message: IMessage) => {
        messagesStore.setArchived(message, !message.archived).catch(() => undefined);
    };

    React.useEffect(() => {
        if (!messagesStore.loaded(appId, archived)) {
            messagesStore.loadMore(appId, archived);
        }
    }, [appId, archived]);

    const renderMessage = (_index: number, message: IMessage) => (
        <Message
            key={message.id}
            fDelete={() => deleteMessage(message)}
            fArchive={() => archiveMessage(message)}
            archived={message.archived}
            onExpand={(expanded) => (expandedState.current[message.id] = expanded)}
            title={message.title}
            date={message.date}
            appName={appStore.getName(message.appid)}
            expanded={expandedState.current[message.id] ?? false}
            content={message.message}
            image={message.image}
            extras={message.extras}
            priority={message.priority}
        />
    );

    const checkIfLoadMore = () => {
        if (!isLoadingMore && messagesStore.canLoadMore(appId, archived)) {
            setLoadingMore(true);
            messagesStore.loadMore(appId, archived).then(() => setLoadingMore(false));
        }
    };

    const messageFooter = () => {
        if (hasMore) {
            return <LoadingSpinner />;
        }
        if (hasMessages) {
            return label("You've reached the end");
        }
        return label(archived ? 'No archived messages' : 'No messages');
    };

    const renderMessages = () => (
        <Virtuoso
            id="messages"
            style={{width: '100%'}}
            useWindowScroll
            totalCount={messages.length}
            endReached={checkIfLoadMore}
            data={messages}
            itemContent={renderMessage}
            components={{
                Footer: messageFooter,
                EmptyPlaceholder: () => label('No messages'),
            }}
        />
    );
    const label = (text: string) => (
        <Grid size={{xs: 12}}>
            <Typography variant="caption" component="div" gutterBottom align="center">
                {text}
            </Typography>
        </Grid>
    );

    const switchView = (_event: React.MouseEvent, next: string | null) => {
        if (next === null) {
            return;
        }
        const target = next === 'archive';
        if (target === archived) {
            return;
        }
        if (target) {
            searchParams.set('view', 'archive');
            setSearchParams(searchParams);
        } else {
            searchParams.delete('view');
            setSearchParams(searchParams);
        }
    };

    const viewToggle = (
        <ToggleButtonGroup
            value={archived ? 'archive' : 'inbox'}
            exclusive
            onChange={switchView}
            size="small"
            style={{marginRight: 5}}>
            <ToggleButton value="inbox" id="view-inbox">
                Inbox
            </ToggleButton>
            <ToggleButton value="archive" id="view-archive">
                Archive
            </ToggleButton>
        </ToggleButtonGroup>
    );

    return (
        <DefaultPage
            title={name}
            rightControl={
                <div>
                    {viewToggle}
                    {app && (
                        <Button
                            id="push-message"
                            variant="contained"
                            color="primary"
                            onClick={() => setPushMessageOpen(true)}
                            style={{marginRight: 5}}>
                            Push Message
                        </Button>
                    )}
                    <Button
                        id="refresh-all"
                        variant="contained"
                        color="primary"
                        onClick={() => messagesStore.refreshByApp(appId, archived)}
                        style={{marginRight: 5}}>
                        Refresh
                    </Button>
                    <Button
                        id="delete-all"
                        variant="contained"
                        disabled={!hasMessages}
                        color="primary"
                        onClick={() => {
                            setDeleteAll(true);
                        }}>
                        {archived ? 'Delete All Archived' : 'Delete All'}
                    </Button>
                </div>
            }>
            {!messagesStore.loaded(appId, archived) ? <LoadingSpinner /> : renderMessages()}

            {deleteAll && (
                <ConfirmDialog
                    title="Confirm Delete"
                    text={
                        archived
                            ? 'Delete all archived messages?'
                            : 'Delete all messages? Archived messages are preserved.'
                    }
                    fClose={() => setDeleteAll(false)}
                    fOnSubmit={() => messagesStore.removeByApp(appId, archived)}
                />
            )}
            {pushMessageOpen && app && (
                <PushMessageDialog
                    appName={app.name}
                    defaultPriority={app.defaultPriority}
                    fClose={() => setPushMessageOpen(false)}
                    fOnSubmit={(message, title, priority) =>
                        messagesStore.sendMessage(app.id, message, title, priority)
                    }
                />
            )}
        </DefaultPage>
    );
});

export default Messages;
