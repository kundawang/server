import {Page} from 'puppeteer';
import {newTest, GotifyTest} from './setup';
import {count, waitForCount} from './utils';
import {afterAll, beforeAll, describe, expect, it} from 'vitest';
import * as auth from './authentication';
import axios from 'axios';
import {IApplication, IMessage} from '../types';

let page: Page;
let gotify: GotifyTest;
beforeAll(async () => {
    gotify = await newTest();
    page = gotify.page;
});

afterAll(async () => await gotify.close());

const axiosAuth = {auth: {username: 'admin', password: 'admin'}};

const createApp = async (name: string): Promise<string> =>
    axios
        .post<IApplication>(`${gotify.url}/application`, {name}, axiosAuth)
        .then((resp) => resp.data.token);

const pushMessage = async (token: string, title: string) =>
    axios.post<IMessage>(
        `${gotify.url}/message`,
        {message: title + ' body', title},
        {headers: {'X-Gotify-Key': token}}
    );

const titles = async (): Promise<string[]> =>
    page.$$eval('#messages .message .title', (els) => els.map((e) => e.textContent ?? ''));

describe('Archive', () => {
    let token: string;
    let keepId: number;
    let dropId: number;

    it('does login', async () => await auth.login(page));
    it('is on all messages with an inbox/archive toggle', async () => {
        await page.waitForSelector('#view-inbox');
        await page.waitForSelector('#view-archive');
    });
    it('creates an app and three messages', async () => {
        token = await createApp('ArchiveApp');
        const a = await pushMessage(token, 'drop-a');
        const b = await pushMessage(token, 'keep');
        const c = await pushMessage(token, 'drop-b');
        dropId = a.data.id;
        keepId = b.data.id;
        void c;
        await page.reload();
        await waitForCount(page, '#messages .message', 3);
    });

    it('archives the keep message and it leaves the inbox', async () => {
        const before = await titles();
        const index = before.indexOf('keep');
        expect(index).toBeGreaterThanOrEqual(0);
        await page.evaluate((i) => {
            (
                document.querySelectorAll('#messages .message .archive')[i] as HTMLButtonElement
            ).click();
        }, index);
        await waitForCount(page, '#messages .message', 2);
        expect(await titles()).not.toContain('keep');
    });

    it('shows the archived message only in the archive view', async () => {
        await page.click('#view-archive');
        await page.waitForFunction(() => location.hash.includes('view=archive'));
        await waitForCount(page, '#messages .message', 1);
        expect(await titles()).toEqual(['keep']);
        // the archive view offers a restore button
        expect(await count(page, '#messages .message .unarchive')).toBe(1);
        expect(await count(page, '#messages .message .archive')).toBe(0);

        await page.click('#view-inbox');
        await page.waitForFunction(() => !location.hash.includes('view=archive'));
        await waitForCount(page, '#messages .message', 2);
    });

    it('keeps the archived message when deleting all inbox messages', async () => {
        await page.click('#delete-all');
        await page.waitForSelector('.confirm-dialog');
        await page.click('.confirm-dialog .confirm');
        await page.waitForSelector('#delete-all:disabled');
        await waitForCount(page, '#messages .message', 0);

        const inbox = await axios.get(`${gotify.url}/message`, axiosAuth);
        expect(inbox.data.messages.length).toBe(0);
        const archive = await axios.get(`${gotify.url}/message?archived=true`, axiosAuth);
        expect(archive.data.messages.map((m: IMessage) => m.id)).toEqual([keepId]);
    });

    it('restores the archived message back into the inbox', async () => {
        await page.click('#view-archive');
        await waitForCount(page, '#messages .message', 1);
        await page.click('#messages .message .unarchive');
        await waitForCount(page, '#messages .message', 0);

        await page.click('#view-inbox');
        await waitForCount(page, '#messages .message', 1);
        expect(await titles()).toEqual(['keep']);

        const stored = await axios.get(`${gotify.url}/message`, axiosAuth);
        expect(stored.data.messages[0].id).toBe(keepId);
        expect(stored.data.messages[0].archived).toBe(false);
    });

    it('is idempotent when archiving twice over the API', async () => {
        const one = await axios.post(`${gotify.url}/message/${keepId}/archive`, {}, axiosAuth);
        const two = await axios.post(`${gotify.url}/message/${keepId}/archive`, {}, axiosAuth);
        expect(one.status).toBe(200);
        expect(two.status).toBe(200);
        expect(two.data.archived).toBe(true);
        const archive = await axios.get(`${gotify.url}/message?archived=true`, axiosAuth);
        expect(archive.data.messages.length).toBe(1);
        // restore for the next step
        await axios.post(`${gotify.url}/message/${keepId}/unarchive`, {}, axiosAuth);
    });

    it('does not allow an application token to change archive state', async () => {
        const response = await axios
            .post(`${gotify.url}/message/${dropId}/archive`, {}, {headers: {'X-Gotify-Key': token}})
            .catch((error) => error.response);
        expect(response.status).toBe(401);
    });
});
