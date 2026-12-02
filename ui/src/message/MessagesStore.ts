import {BaseStore} from '../common/BaseStore';
import {
    action,
    computed,
    IComputedValue,
    IObservableArray,
    observable,
    reaction,
    runInAction,
} from 'mobx';
import axios, {AxiosResponse} from 'axios';
import * as config from '../config';
import {SnackReporter} from '../snack/SnackManager';
import {IApplication, IMessage, IPagedMessages} from '../types';
import {closeSnackbar, SnackbarKey} from 'notistack';

const AllMessages = -1;

// The archive is a single virtual application id used as the store key for the
// archived "All Messages" view.
const ArchiveMessages = -2;

type ViewKey = number;

interface MessagesState {
    messages: IObservableArray<IMessage>;
    hasMore: boolean;
    nextSince: number;
    loaded: boolean;
    loading: boolean;
    archived: boolean;
}

interface PendingDelete {
    key: SnackbarKey;
    message: IMessage;
}

export class MessagesStore {
    @observable private accessor state: Record<string, MessagesState> = {};
    @observable private accessor pendingDeletes: Map<number, PendingDelete> = observable.map();

    public constructor(
        private readonly appStore: BaseStore<IApplication>,
        private readonly snack: SnackReporter
    ) {
        reaction(() => appStore.getItems(), this.createEmptyStatesForApps);
    }

    private keyOf = (appId: ViewKey, archived: boolean) => `${appId}:${archived}`;

    private stateOf = (appId: ViewKey, archived: boolean, create = true) => {
        const key = this.keyOf(appId, archived);
        if (!this.state[key] && create) {
            this.state[key] = this.emptyState(archived);
        }
        return this.state[key] || this.emptyState(archived);
    };

    public loaded = (appId: ViewKey, archived: boolean) =>
        this.stateOf(appId, archived, /*create*/ false).loaded;

    public canLoadMore = (appId: ViewKey, archived: boolean) =>
        this.stateOf(appId, archived, /*create*/ false).hasMore;

    @action
    public loadMore = async (appId: ViewKey, archived: boolean) => {
        const state = this.stateOf(appId, archived);
        if (!state.hasMore || state.loading) {
            return Promise.resolve();
        }
        state.loading = true;

        try {
            const pagedResult = await this.fetchMessages(appId, archived, state.nextSince).then(
                (resp) => resp.data
            );
            runInAction(() => {
                const oldest = state.messages[state.messages.length - 1];
                state.messages.push(
                    ...pagedResult.messages.filter(({id}) => !oldest || id < oldest.id)
                );
                state.nextSince = pagedResult.paging.since ?? 0;
                state.hasMore = 'next' in pagedResult.paging;
                state.loaded = true;
            });
        } finally {
            runInAction(() => (state.loading = false));
        }

        return Promise.resolve();
    };

    @action
    public publishSingleMessage = (message: IMessage) => {
        // new messages always arrive in the inbox
        this.stateOf(AllMessages, false).messages.unshift(message);
        this.stateOf(message.appid, false).messages.unshift(message);
    };

    // Handles a message arriving over the websocket. New messages land in the
    // inbox, archived-state changes move the existing message between views.
    @action
    public publishRealtimeMessage = (message: IMessage) => {
        if (this.hasMessage(message.id)) {
            this.publishArchivedChange(message);
        } else if (!message.archived) {
            this.publishSingleMessage(message);
        } else {
            // an archived message unknown to the local caches only belongs in
            // the archive views
            this.stateOf(AllMessages, true).messages.unshift(message);
            this.stateOf(message.appid, true).messages.unshift(message);
        }
    };

    public hasMessage = (id: number): boolean => {
        return Object.values(this.state).some((view) =>
            view.messages.some((message) => message.id === id)
        );
    };

    // Whether a message is already present in any local view. Used to tell a
    // newly created message apart from an archived-state change arriving over
    // the same websocket channel.
    public knownMessage = (id: number): boolean => this.hasMessage(id);

    // Applies an archived-state change received over the websocket or produced
    // by a local action, moving the message between the inbox and archive views.
    @action
    public publishArchivedChange = (message: IMessage) => {
        const fromArchived = !message.archived;
        const toArchived = message.archived;

        this.moveMessage(AllMessages, fromArchived, toArchived, message);
        this.moveMessage(message.appid, fromArchived, toArchived, message);
    };

    @action
    private moveMessage = (
        appId: ViewKey,
        fromArchived: boolean,
        toArchived: boolean,
        message: IMessage
    ) => {
        const from = this.stateOf(appId, fromArchived, /*create*/ false);
        this.removeFromList(from.messages, message);

        const to = this.stateOf(appId, toArchived, /*create*/ false);
        if (!to.messages.some((existing) => existing.id === message.id)) {
            to.messages.unshift(message);
        }
    };

    @action
    public removeByApp = async (appId: ViewKey, archived: boolean) => {
        const archivedQuery = archived ? '?archived=true' : '';
        if (appId === AllMessages || appId === ArchiveMessages) {
            // a bulk delete only touches messages of the current view: inbox
            // deletes preserve archived messages and vice versa
            await axios.delete(config.get('url') + 'message' + archivedQuery);
            this.snack(archived ? 'Deleted all archived messages' : 'Deleted all messages');
        } else {
            await axios.delete(
                config.get('url') + 'application/' + appId + '/message' + archivedQuery
            );
            this.snack(`Deleted all messages from ${this.appStore.getByID(appId).name}`);
        }
        // reset every cached view so stale messages from other views cannot leak back
        this.clearAll();
        await this.loadMore(appId, archived);
    };

    @action
    public addPendingDelete = (pending: PendingDelete) =>
        this.pendingDeletes.set(pending.message.id, pending);

    @action
    public cancelPendingDelete = (message: IMessage): boolean => {
        const pending = this.pendingDeletes.get(message.id);
        if (pending) {
            this.pendingDeletes.delete(message.id);
            closeSnackbar(pending.key);
        }
        return !!pending;
    };

    @action
    public executePendingDeletes = () =>
        Array.from(this.pendingDeletes.values()).forEach(({message}) => this.removeSingle(message));

    public visible = (message: number): boolean => !this.pendingDeletes.has(message);

    @action
    public removeSingle = async (message: IMessage) => {
        if (!this.pendingDeletes.has(message.id)) {
            return;
        }

        await axios.delete(config.get('url') + 'message/' + message.id, {
            adapter: 'fetch',
            fetchOptions: {keepalive: true},
        });
        this.removeFromView(this.stateOf(AllMessages, false).messages, message);
        this.removeFromView(this.stateOf(AllMessages, true).messages, message);
        this.removeFromView(this.stateOf(message.appid, false).messages, message);
        this.removeFromView(this.stateOf(message.appid, true).messages, message);
        this.cancelPendingDelete(message);
    };

    @action
    public setArchived = async (message: IMessage, archived: boolean) => {
        const actionName = archived ? 'archive' : 'unarchive';
        await axios.post(config.get('url') + 'message/' + message.id + '/' + actionName);
        const updated: IMessage = {...message, archived};
        this.publishArchivedChange(updated);
        this.snack(archived ? 'Message archived' : 'Message restored');
        return updated;
    };

    public sendMessage = async (
        appId: number,
        message: string,
        title: string,
        priority: number
    ): Promise<void> => {
        const app = this.appStore.getByID(appId);
        const payload: Pick<IMessage, 'appid' | 'title' | 'message' | 'priority'> = {
            appid: appId,
            message,
            priority,
            title,
        };

        await axios.post(`${config.get('url')}message`, payload);
        this.snack(`Message sent to ${app.name}`);
    };

    @action
    public clearAll = () => {
        this.state = {};
        this.createEmptyStatesForApps(this.appStore.getItems());
    };

    @action
    public refreshByApp = async (appId: ViewKey, archived: boolean) => {
        this.clearAll();
        this.loadMore(appId, archived);
    };

    @action
    private removeFromList(messages: IMessage[], messageToDelete: IMessage): false | number {
        if (messages) {
            const index = messages.findIndex((message) => message.id === messageToDelete.id);
            if (index !== -1) {
                messages.splice(index, 1);
                return index;
            }
        }
        return false;
    }

    @action
    private removeFromView(messages: IMessage[] | undefined, messageToDelete: IMessage) {
        if (messages) {
            this.removeFromList(messages, messageToDelete);
        }
    }

    private fetchMessages = (
        appId: ViewKey,
        archived: boolean,
        since: number
    ): Promise<AxiosResponse<IPagedMessages>> => {
        const archivedQuery = archived ? '&archived=true' : '';
        if (appId === AllMessages || appId === ArchiveMessages) {
            return axios.get(config.get('url') + 'message?since=' + since + archivedQuery);
        } else {
            return axios.get(
                config.get('url') +
                    'application/' +
                    appId +
                    '/message?since=' +
                    since +
                    archivedQuery
            );
        }
    };

    private getUnCached = (appId: ViewKey, archived: boolean): Array<IMessage> => {
        const appToImage: Partial<Record<string, string>> = this.appStore
            .getItems()
            .reduce((all, app) => ({...all, [app.id]: app.image}), {});

        return this.stateOf(appId, archived, false)
            .messages.filter((message) => !this.pendingDeletes.has(message.id))
            .map((message: IMessage): IMessage => ({...message, image: appToImage[message.appid]}));
    };

    private cache = new Map<string, IComputedValue<Array<IMessage>>>();

    public get = (appId: ViewKey, archived: boolean): Array<IMessage> => {
        const key = this.keyOf(appId, archived);
        let cached = this.cache.get(key);
        if (!cached) {
            cached = computed(() => this.getUnCached(appId, archived));
            this.cache.set(key, cached);
        }
        return cached.get();
    };

    private clearCache = () => this.cache.clear();

    private createEmptyStatesForApps = (apps: IApplication[]) => {
        apps.map((app) => app.id).forEach((id) => {
            this.stateOf(id, /*archived*/ false, /*create*/ true);
            this.stateOf(id, /*archived*/ true, /*create*/ true);
        });
        this.stateOf(AllMessages, false, true);
        this.stateOf(AllMessages, true, true);
        this.clearCache();
    };

    private emptyState = (archived: boolean): MessagesState => ({
        messages: observable.array(),
        hasMore: true,
        nextSince: 0,
        loaded: false,
        loading: false,
        archived,
    });
}
