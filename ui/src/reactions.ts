import {reaction} from 'mobx';
import * as Notifications from './snack/browserNotification';
import {StoreMapping} from './stores';
import {isRetraction} from './message/WebSocketStore';

const AUDIO_REPEAT_DELAY = 1000;

export const registerReactions = (stores: StoreMapping) => {
    window.addEventListener('pagehide', stores.messagesStore.executePendingDeletes);

    const clearAll = () => {
        stores.messagesStore.clearAll();
        stores.appStore.clear();
        stores.clientStore.clear();
        stores.userStore.clear();
        stores.wsStore.close();
    };

    let audio: HTMLAudioElement | undefined;
    let lastAudio = 0;

    const loadAll = () => {
        stores.wsStore.listen(
            (event) => {
                if (isRetraction(event)) {
                    stores.messagesStore.removeRetracted(event.id, event.cursor);
                    return;
                }
                stores.messagesStore.publishSingleMessage(event);
                Notifications.notifyNewMessage(event);
                if (event.priority >= 4 && Date.now() > lastAudio + AUDIO_REPEAT_DELAY) {
                    lastAudio = Date.now();

                    audio ??= new Audio('static/notification.ogg');
                    audio.currentTime = 0;
                    audio.play();
                }
            },
            // Catch up on messages that were retracted while the WebSocket was
            // disconnected. Runs on every (re)connect.
            () => stores.messagesStore.syncRetractions()
        );
        stores.appStore.refresh();
    };

    reaction(
        () => stores.currentUser.loggedIn,
        (loggedIn) => {
            if (loggedIn) {
                loadAll();
            } else {
                clearAll();
            }
        }
    );

    let elevationTimerId: number | undefined = undefined;
    reaction(
        () => stores.currentUser.user.elevatedUntil,
        () => {
            window.clearTimeout(elevationTimerId);
            const disableAfter = stores.elevateStore.refreshElevated();
            if (disableAfter > 0) {
                elevationTimerId = window.setTimeout(
                    () => stores.elevateStore.refreshElevated(),
                    disableAfter
                );
            }
        },
        {fireImmediately: true}
    );

    reaction(
        () => stores.currentUser.connectionErrorMessage,
        (connectionErrorMessage) => {
            if (!connectionErrorMessage) {
                clearAll();
                loadAll();
                stores.currentUser.refreshKey++;
            }
        }
    );
};
