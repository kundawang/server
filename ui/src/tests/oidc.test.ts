import axios from 'axios';
import {Browser, Page} from 'puppeteer';
import {afterAll, beforeAll, describe, expect, it} from 'vitest';
import {newTest, GotifyTest} from './setup';
import {DEX_PASSWORD, DexUser} from './dex';
import {waitForExists} from './utils';
import * as selector from './selector';
import * as auth from './authentication';

const linkUser: DexUser = {email: 'link@gotify.net', username: 'linkuser', userID: 'id-link'};
const dupUser1: DexUser = {email: 'dup1@gotify.net', username: 'dupuser', userID: 'id-dup-1'};
const dupUser2: DexUser = {email: 'dup2@gotify.net', username: 'dupuser', userID: 'id-dup-2'};

const createLocalUser = async (url: string, name: string, pass: string): Promise<void> =>
    axios.post(
        `${url}/user`,
        {name, pass, admin: false},
        {auth: {username: 'admin', password: 'admin'}}
    );

const loginWithOIDC = async (page: Page, user: DexUser): Promise<void> => {
    await waitForExists(page, selector.heading(), 'Login');
    const href = await page.$eval('#oidc-login', (a) => (a as HTMLAnchorElement).href);
    await page.goto(href);

    await page.waitForSelector('#login');
    await page.type('#login', user.email);
    await page.type('#password', DEX_PASSWORD);
    await page.click('#submit-login');
};

const expectLoggedIn = async (page: Page): Promise<void> => {
    await waitForExists(page, selector.heading(), 'All Messages');
};

const oidcError = async (page: Page): Promise<string> => {
    await page.waitForFunction(() => document.location.pathname.includes('/auth/oidc/callback'));
    return page.evaluate(() => document.body.innerText);
};

const expectLinkConfirmation = async (page: Page, username: string): Promise<void> => {
    await page.waitForFunction(() => document.location.hash.includes('/oidc/link'));
    await waitForExists(page, selector.heading(), 'Confirm OIDC account link');
    const body = await page.evaluate(() => document.body.innerText);
    expect(body).toContain(username);
};

const expectLinkLoginRedirect = async (page: Page): Promise<void> => {
    await page.waitForFunction(() => document.location.hash.includes('/login'));
    await page.waitForFunction(() =>
        decodeURIComponent(document.location.hash).includes('/oidc/link')
    );
};

// clearSession logs out of gotify and removes all cookies for the origin,
// including the pending OIDC link credential.
const clearSession = async (browser: Browser): Promise<void> => {
    const client = await browser.target().createCDPSession();
    await client.send('Network.clearBrowserCookies');
};

describe('OIDC login of an existing local user without link-by-username', () => {
    let gotify: GotifyTest;
    let page: Page;
    beforeAll(async () => {
        gotify = await newTest('', {
            oidc: {autoRegister: true, linkByUsername: false, users: [linkUser]},
        });
        page = gotify.page;
        await createLocalUser(gotify.url, linkUser.username, 'localpass');
    });
    afterAll(async () => await gotify.close());

    it('rejects the oidc login because linking is disabled', async () => {
        await loginWithOIDC(page, linkUser);
        expect(await oidcError(page)).toContain(
            `a local user with the username ${linkUser.username} already exists and linking by username is disabled`
        );
    });

    it('still allows the local user to log in with a password', async () => {
        await page.goto(gotify.url);
        await auth.login(page, 'linkuser', 'localpass');
        await auth.logout(page);
    });
});

describe('OIDC login of an existing local user with link-by-username', () => {
    let gotify: GotifyTest;
    let page: Page;
    beforeAll(async () => {
        gotify = await newTest('', {
            oidc: {autoRegister: true, linkByUsername: true, users: [linkUser]},
        });
        page = gotify.page;
        await createLocalUser(gotify.url, linkUser.username, 'localpass');
    });
    afterAll(async () => await gotify.close());

    it('asks the account owner to confirm the link', async () => {
        await loginWithOIDC(page, linkUser);
        // Not logged in yet, so the page asks the owner to authenticate first.
        await expectLinkLoginRedirect(page);
    });

    it('does not log in or bind the account before confirmation', async () => {
        await auth.login(page, 'linkuser', 'localpass');
        await expectLinkConfirmation(page, linkUser.username);
        const current = await page.evaluate(() =>
            fetch('current/user').then((resp) => resp.json())
        );
        // The local account is still unbound.
        expect(current.oidcId ?? null).toBeNull();
        // The OIDC login itself did not create a session: the client that
        // logged in here is the local one, not the OIDC login.
        expect(current.clientId).toBeGreaterThan(0);
    });

    it('links the existing local user after confirmation', async () => {
        // The owner's session from the previous step confirms the link.
        await page.click('#oidc-link-confirm');
        await expectLoggedIn(page);
        const current = await page.evaluate(() =>
            fetch('current/user').then((resp) => resp.json())
        );
        expect(current.name).toBe(linkUser.username);
    });

    it('logs in the linked user via OIDC without asking again', async () => {
        await auth.logout(page);
        await page.goto(gotify.url);
        await loginWithOIDC(page, linkUser);
        await expectLoggedIn(page);
    });
});

describe('OIDC link cancellation', () => {
    let gotify: GotifyTest;
    let page: Page;
    beforeAll(async () => {
        gotify = await newTest('', {
            oidc: {autoRegister: true, linkByUsername: true, users: [linkUser]},
        });
        page = gotify.page;
        await createLocalUser(gotify.url, linkUser.username, 'localpass');
    });
    afterAll(async () => await gotify.close());

    it('cancels the pending link and does not bind the account', async () => {
        await loginWithOIDC(page, linkUser);
        await auth.login(page, 'linkuser', 'localpass');
        await expectLinkConfirmation(page, linkUser.username);
        await page.click('#oidc-link-cancel');
        // The owner's local session is kept, but no OIDC session was created.
        await expectLoggedIn(page);
        await auth.logout(page);
    });

    it('still requires confirmation on the next OIDC login', async () => {
        // The cancelled link's credential cookie is gone, so a new pending link
        // is created and the account is still unbound.
        await page.goto(gotify.url);
        await loginWithOIDC(page, linkUser);
        await expectLinkLoginRedirect(page);
        await auth.login(page, 'linkuser', 'localpass');
        await expectLinkConfirmation(page, linkUser.username);
    });
});

describe('OIDC login with two identities sharing the same username', () => {
    let gotify: GotifyTest;
    let page: Page;
    beforeAll(async () => {
        gotify = await newTest('', {
            oidc: {autoRegister: true, linkByUsername: true, users: [dupUser1, dupUser2]},
        });
        page = gotify.page;
    });
    afterAll(async () => await gotify.close());

    it('auto-registers the first identity', async () => {
        await loginWithOIDC(page, dupUser1);
        await expectLoggedIn(page);
    });

    it('clears session', () => clearSession(gotify.browser));
    it('rejects the second identity with same username', async () => {
        await page.goto(gotify.url);
        await loginWithOIDC(page, dupUser2);
        expect(await oidcError(page)).toContain(
            `the user ${dupUser2.username} is already bound to a different OIDC identity`
        );
    });
});
