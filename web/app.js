let backend = null;
let bootConfig = null;
// Display name for the signed-in account (AT Protocol handle, or SQLite username).
let currentUser = null;
// Stable identity for ownership checks: the DID on AT Protocol (survives handle
// changes), the username on SQLite.
let currentUserId = null;
let selectedConversation = null;
// Snapshot of the selected conversation's last_seen_at, captured when the user
// opens it. Used to badge feed videos as "New". Captured (not refetched) so the
// 3s auto-refresh during transcoding doesn't wipe the dots mid-session.
let currentFeedSeenAt = null;
let videoPollTimer = null;

function clearVideoPollTimer() {
    if (videoPollTimer) {
        clearTimeout(videoPollTimer);
        videoPollTimer = null;
    }
}

// ---- Pull-to-refresh ----
const PULL_THRESHOLD = 70;

// refresh() reloads whichever view is on screen. Shared by pull-to-refresh.
async function refresh() {
    const detail = document.getElementById('conversation-detail');
    const detailOpen = detail && !detail.classList.contains('hidden');
    if (detailOpen && selectedConversation) {
        await Promise.all([
            loadVideos(selectedConversation.id),
            loadMembers(selectedConversation.id),
        ]);
    } else {
        await loadConversations();
    }
}

// refreshFromButton drives the same reload from a tapped button, spinning the
// button's icon while it runs so there's clear touch feedback.
async function refreshFromButton(button) {
    if (!button || button.disabled) {
        return;
    }
    button.disabled = true;
    button.classList.add('refreshing');
    try {
        await refresh();
        // Small minimum so the spinner doesn't flash on fast networks.
        await new Promise(resolve => setTimeout(resolve, 200));
    } catch (error) {
        console.error('Refresh failed:', error);
    } finally {
        button.classList.remove('refreshing');
        button.disabled = false;
    }
}

function initPullToRefresh() {
    if (!('ontouchstart' in window)) {
        return;
    }
    const indicator = document.getElementById('pull-indicator');
    const main = document.querySelector('main');
    if (!indicator || !main) {
        return;
    }

    let startY = 0;
    let distance = 0;
    let pulling = false;

    const appVisible = () => !document.getElementById('app-section').classList.contains('hidden');
    const clearPull = () => {
        main.style.transition = 'transform 0.2s ease';
        main.style.transform = '';
        indicator.classList.remove('visible', 'ready');
        setTimeout(() => {
            main.style.transition = '';
            indicator.style.transform = '';
        }, 220);
    };

    window.addEventListener('touchstart', (e) => {
        if (!appVisible() || window.scrollY > 0) {
            pulling = false;
            return;
        }
        pulling = true;
        startY = e.touches[0].screenY;
        distance = 0;
        main.style.transition = 'none';
    }, { passive: true });

    window.addEventListener('touchmove', (e) => {
        if (!pulling) {
            return;
        }
        distance = e.touches[0].screenY - startY;
        if (distance <= 0) {
            distance = 0;
            main.style.transform = '';
            indicator.classList.remove('visible', 'ready');
            return;
        }
        // Dampen so the pull feels weighty, like a native rubber-band.
        main.style.transform = `translateY(${distance * 0.5}px)`;
        indicator.classList.add('visible');
        indicator.style.transform = `rotate(${Math.min(distance / PULL_THRESHOLD, 1) * 270}deg)`;
        indicator.classList.toggle('ready', distance >= PULL_THRESHOLD);
    }, { passive: true });

    const finish = async () => {
        if (!pulling) {
            return;
        }
        pulling = false;
        if (distance < PULL_THRESHOLD) {
            clearPull();
            return;
        }
        // Hold a gap and spin while we reload.
        main.style.transition = 'transform 0.2s ease';
        main.style.transform = 'translateY(56px)';
        indicator.classList.add('refreshing');
        indicator.classList.remove('ready');
        try {
            await refresh();
            // Small minimum display so the spinner doesn't flash on fast networks.
            await new Promise(resolve => setTimeout(resolve, 300));
        } catch (error) {
            console.error('Pull-to-refresh failed:', error);
        } finally {
            indicator.classList.remove('refreshing', 'visible');
            main.style.transform = '';
            setTimeout(() => {
                main.style.transition = '';
                indicator.style.transform = '';
            }, 220);
        }
    };

    window.addEventListener('touchend', finish);
    window.addEventListener('touchcancel', finish);
}

document.addEventListener('DOMContentLoaded', () => {
    registerServiceWorker();
    bindFilePickerLabel();
    initPullToRefresh();
    boot();
});

// boot asks the server which backend it runs. A failure is reported inline and
// never falls back to SQLite, so a misconfigured or unreachable server can't
// drop the user into the wrong sign-in screen.
async function boot() {
    document.getElementById('auth-loading').classList.remove('hidden');
    document.getElementById('boot-error').classList.add('hidden');
    document.getElementById('auth-section').classList.add('hidden');
    document.getElementById('atproto-auth').classList.add('hidden');
    document.getElementById('app-section').classList.add('hidden');

    try {
        const response = await fetch('/api/config');
        if (!response.ok) {
            throw new Error(`config: ${response.status}`);
        }
        const config = await response.json();
        if (!config || (config.backend !== 'sqlite' && config.backend !== 'atproto')) {
            throw new Error('config: unknown backend');
        }
        backend = config.backend;
        bootConfig = config;
    } catch (error) {
        console.error('Error loading config:', error);
        backend = null;
        bootConfig = null;
        showBootError('Waffle could not reach the server. Check your connection, then retry.');
        return;
    }

    await restoreSession();
}

function showBootError(message) {
    document.getElementById('auth-loading').classList.add('hidden');
    document.getElementById('auth-section').classList.add('hidden');
    document.getElementById('atproto-auth').classList.add('hidden');
    document.getElementById('app-section').classList.add('hidden');
    document.getElementById('boot-error').classList.remove('hidden');
    document.getElementById('boot-error-message').textContent = message || '';
}

function getInviteCodeFromURL() {
    return new URLSearchParams(window.location.search).get('invite');
}

// clearInviteParam drops the invite query param so a link is redeemed once and
// can't re-submit in a loop on refresh.
function clearInviteParam() {
    const url = new URL(window.location.href);
    if (!url.searchParams.has('invite')) {
        return;
    }
    url.searchParams.delete('invite');
    const query = url.searchParams.toString();
    window.history.replaceState({}, '', url.pathname + (query ? `?${query}` : '') + url.hash);
}

function prefillInviteCode() {
    const inviteCode = getInviteCodeFromURL();
    if (!inviteCode) {
        return;
    }
    ['invite-code', 'atproto-oauth-invite', 'atproto-invite'].forEach(id => {
        const input = document.getElementById(id);
        if (input && !input.value) {
            input.value = inviteCode;
        }
    });
    if (backend === 'atproto') {
        return;
    }
    const usernameInput = document.getElementById('username');
    if (usernameInput) {
        usernameInput.focus();
    }
}

// currentAuthMessageId is the inline status area for the active sign-in screen.
function currentAuthMessageId() {
    return backend === 'atproto' ? 'atproto-message' : 'auth-message';
}

// login_error messages map the coarse codes the OAuth callback redirects with
// onto short, friendly copy. Unknown codes fall back to the generic failure line.
const LOGIN_ERROR_MESSAGES = {
    oauth_denied: 'Sign-in was canceled.',
    oauth_expired: 'Sign-in expired. Please try again.',
    oauth_invalid: 'Sign-in failed. Please try again.',
    oauth_failed: 'Sign-in failed. Please try again.',
};

// consumeLoginErrorParam turns a failed OAuth redirect into a message and then
// drops the query param, so a refresh doesn't repeat it. Returns '' when there
// was no login error to report.
function consumeLoginErrorParam() {
    const code = new URLSearchParams(window.location.search).get('login_error');
    if (!code) {
        return '';
    }
    const url = new URL(window.location.href);
    url.searchParams.delete('login_error');
    const query = url.searchParams.toString();
    window.history.replaceState({}, '', url.pathname + (query ? `?${query}` : '') + url.hash);
    return Object.hasOwn(LOGIN_ERROR_MESSAGES, code)
        ? LOGIN_ERROR_MESSAGES[code]
        : 'Sign-in failed. Please try again.';
}

// applyAuthOptions shows only the sign-in methods this server enabled. OAuth is
// the primary path; the dev password form sits behind a disclosure when both are
// on, and is expanded when it is the only way in.
function applyAuthOptions() {
    const oauthBlock = document.getElementById('atproto-oauth-block');
    const devLogin = document.getElementById('atproto-dev-login');
    const oauthOn = !!(bootConfig && bootConfig.oauth_login);
    const devOn = !!(bootConfig && bootConfig.dev_login);

    if (oauthBlock) {
        oauthBlock.classList.toggle('hidden', !oauthOn);
    }
    if (devLogin) {
        devLogin.classList.toggle('hidden', !devOn);
        devLogin.open = devOn && !oauthOn;
    }
    const devSummary = document.getElementById('atproto-dev-login-summary');
    if (devSummary) {
        // A dev-only deployment has nothing to disclose, so no summary is shown.
        devSummary.classList.toggle('hidden', !oauthOn);
    }

    const defaultPDS = normalize(bootConfig && bootConfig.default_pds);
    const pdsInput = document.getElementById('atproto-pds');
    if (pdsInput && !pdsInput.value && defaultPDS) {
        pdsInput.value = defaultPDS;
    }

    if (!oauthOn && !devOn) {
        setMessage('atproto-message', 'Sign-in is not configured on this server.');
    }
}

function showAuth() {
    document.getElementById('auth-loading').classList.add('hidden');
    document.getElementById('boot-error').classList.add('hidden');
    document.getElementById('app-section').classList.add('hidden');

    const isATP = backend === 'atproto';
    document.getElementById('auth-section').classList.toggle('hidden', isATP);
    document.getElementById('atproto-auth').classList.toggle('hidden', !isATP);

    if (isATP) {
        applyAuthOptions();
        const loginError = consumeLoginErrorParam();
        if (loginError) {
            setMessage('atproto-message', loginError);
        }
    }

    prefillInviteCode();
}

function normalize(value) {
    return (value || '').trim();
}

function registerServiceWorker() {
    if (!('serviceWorker' in navigator)) {
        return;
    }

    navigator.serviceWorker.register('/service-worker.js').catch(error => {
        console.error('Service worker registration failed:', error);
    });
}

function bindFilePickerLabel() {
    const input = document.getElementById('video-file');
    const label = document.getElementById('file-picker-label');
    const uploadButton = document.getElementById('upload-button');
    if (!input || !label) {
        return;
    }

    input.addEventListener('change', () => {
        const hasFile = input.files.length > 0;
        label.textContent = hasFile ? input.files[0].name : 'No video selected';
        if (uploadButton) {
            uploadButton.disabled = !hasFile;
        }
    });
}

function pickVideo(record) {
    const input = document.getElementById('video-file');
    if (!input) {
        return;
    }
    input.removeAttribute('capture');
    if (record) {
        input.setAttribute('capture', 'environment');
    }
    input.click();
}

function setMessage(id, message) {
    const el = document.getElementById(id);
    if (el) {
        el.textContent = message || '';
    }
}

function setLoading(buttonId, loading, originalText) {
    const button = document.getElementById(buttonId);
    if (!button) {
        return;
    }
    button.disabled = loading;
    if (loading) {
        if (!button.dataset.originalText) {
            button.dataset.originalText = originalText || button.textContent;
        }
        button.textContent = '…';
    } else {
        button.textContent = button.dataset.originalText || originalText || button.textContent;
    }
}

// applyIdentity records the signed-in account: a stable ID for ownership checks
// and a readable name for display. Covers both backends' /api/me shapes.
function applyIdentity(data) {
    const id = (data && (data.did || data.username)) || '';
    currentUserId = id || null;
    currentUser = (data && (data.handle || data.username)) || id || null;
}

// resetSession clears all signed-in state and view data without touching the
// server. Used by logout and by session-expiry handling.
function resetSession() {
    clearVideoPollTimer();
    currentUser = null;
    currentUserId = null;
    selectedConversation = null;
    currentFeedSeenAt = null;
    document.getElementById('app-section').classList.add('hidden');
    document.getElementById('conversation-detail').classList.add('hidden');
    document.getElementById('home-panel').classList.remove('hidden');
    document.getElementById('conversations-list').innerHTML = '';
    document.getElementById('videos-list').innerHTML = '<p class="empty-state">No waffles here yet.</p>';
    document.getElementById('upload-status').textContent = '';
    setMessage('auth-message', '');
    setMessage('atproto-message', '');
    document.getElementById('upload-button').disabled = true;
    document.getElementById('share-invite-button').disabled = true;
    const createUsername = document.getElementById('create-username');
    if (createUsername) {
        createUsername.value = '';
    }
    const conversationName = document.getElementById('conversation-name');
    if (conversationName) {
        conversationName.value = '';
    }
    const password = document.getElementById('atproto-password');
    if (password) {
        password.value = '';
    }
    const atpInvite = document.getElementById('atproto-invite');
    if (atpInvite) {
        atpInvite.value = '';
    }
    const oauthInvite = document.getElementById('atproto-oauth-invite');
    if (oauthInvite) {
        oauthInvite.value = '';
    }
    const oauthHandle = document.getElementById('atproto-handle');
    if (oauthHandle) {
        oauthHandle.value = '';
    }
}

function handleSessionExpired() {
    resetSession();
    showAuth();
    setMessage(currentAuthMessageId(), 'Please sign in again.');
}

// handleUnauthorizedResponse returns the user to the sign-in screen when a
// protected call comes back 401. It ignores 401s with no session, because some
// endpoints (an invalid invite code on SQLite) reuse 401 for a normal error.
function handleUnauthorizedResponse(response) {
    if (response.status !== 401 || !currentUserId) {
        return false;
    }
    handleSessionExpired();
    return true;
}

// readErrorMessage pulls a readable message out of an error response.
async function readErrorMessage(response, fallback) {
    let text = '';
    try {
        text = (await response.text()).trim();
    } catch (error) {
        return fallback;
    }
    if (!text) {
        return fallback;
    }
    try {
        const data = JSON.parse(text);
        const message = data && (data.error || data.message);
        if (message) {
            return String(message).replace(/_/g, ' ');
        }
    } catch (error) {
        // Plain-text error body: use it as-is below.
    }
    return text;
}

async function restoreSession() {
    try {
        const response = await fetch('/api/me');
        if (!response.ok) {
            resetSession();
            showAuth();
            return;
        }

        const data = await response.json();
        applyIdentity(data);
        document.getElementById('auth-loading').classList.add('hidden');
        document.getElementById('boot-error').classList.add('hidden');
        document.getElementById('auth-section').classList.add('hidden');
        document.getElementById('atproto-auth').classList.add('hidden');
        document.getElementById('app-section').classList.remove('hidden');
        renderConversations(data.conversations || []);
        submitPendingInvite();
    } catch (error) {
        console.error('Error restoring session:', error);
        showAuth();
    }
}

// submitPendingInvite redeems a ?invite= link once: right after signing in, and
// when an already signed-in visitor opens an invite link.
async function submitPendingInvite() {
    const inviteCode = getInviteCodeFromURL();
    if (!inviteCode || !currentUserId) {
        return;
    }

    // Drop the param before the request so a failure can't loop on refresh.
    clearInviteParam();

    const payload = backend === 'atproto'
        ? { invite_code: inviteCode }
        : { invite_code: inviteCode, username: currentUserId };

    try {
        const response = await fetch('/api/conversations/join', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(payload)
        });

        if (response.ok) {
            setMessage('app-message', `Joined group with invite ${inviteCode}.`);
            await loadConversations();
            return;
        }

        // AT Protocol reports a bad code as 404 and an owner whose credentials
        // are gone as 503; both stay inline so the visitor is not signed out.
        if (response.status === 404 || (response.status === 401 && backend !== 'atproto')) {
            setMessage('app-message', 'That invite code is invalid.');
            return;
        }
        if (response.status === 401 && handleUnauthorizedResponse(response)) {
            return;
        }
        if (response.status === 503) {
            setMessage('app-message', 'The group owner needs to sign in again before you can join.');
            return;
        }
        setMessage('app-message', await readErrorMessage(response, 'Could not join group.'));
    } catch (error) {
        console.error('Error joining from invite link:', error);
        setMessage('app-message', 'Error joining group.');
    }
}

// oauthStartErrorMessage turns a failed /api/atproto/oauth/start into one short
// line. The server only sends coarse codes, never upstream text.
function oauthStartErrorMessage(status, code) {
    switch (code) {
        case 'invalid_input':
        case 'invalid_request':
            return 'That handle or PDS URL was not recognised.';
        case 'rate_limited':
            return 'Too many sign-in attempts. Wait a moment, then try again.';
        case 'oauth_capacity':
            return 'Sign-in is busy right now. Please try again in a moment.';
        case 'oauth_unavailable':
            return 'AT Protocol sign-in is unavailable right now.';
        default:
            return status === 429
                ? 'Too many sign-in attempts. Wait a moment, then try again.'
                : 'Could not start sign-in. Please try again.';
    }
}

// startOAuthLogin hands a handle or PDS URL to the server, which answers with the
// PDS authorization URL to visit. The invite code travels in the request so the
// callback can redeem it after the account is signed in.
async function startOAuthLogin() {
    const handleInput = document.getElementById('atproto-handle');
    const inviteInput = document.getElementById('atproto-oauth-invite');
    const identity = normalize(handleInput.value);
    const inviteCode = normalize(inviteInput.value);

    setMessage('atproto-message', '');
    if (!identity) {
        setMessage('atproto-message', 'Enter your handle or PDS URL.');
        handleInput.focus();
        return;
    }

    setLoading('atproto-oauth-button', true, 'Sign in with AT Protocol');
    try {
        const response = await fetch('/api/atproto/oauth/start', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ input: identity, invite_code: inviteCode })
        });

        if (!response.ok) {
            const data = await response.json().catch(() => null);
            const code = (data && (data.error || data.message)) || '';
            setMessage('atproto-message', oauthStartErrorMessage(response.status, code));
            return;
        }

        const data = await response.json();
        if (!data || !data.redirect_url) {
            setMessage('atproto-message', 'Sign-in failed. Please try again.');
            return;
        }

        let redirectTarget = null;
        try {
            const parsed = new URL(data.redirect_url);
            if (parsed.protocol === 'https:') {
                redirectTarget = parsed.toString();
            }
        } catch {
            redirectTarget = null;
        }
        if (!redirectTarget) {
            setMessage('atproto-message', 'Sign-in failed. Please try again.');
            return;
        }

        // Leave the PDS URL and invite code in place: the browser restores this
        // page on a canceled sign-in, and a retry should not need retyping.
        window.location.assign(redirectTarget);
    } catch (error) {
        console.error('OAuth sign in failed:', error);
        setMessage('atproto-message', 'Could not reach the server.');
    } finally {
        setLoading('atproto-oauth-button', false);
    }
}

async function signInWithATProto() {
    const pdsInput = document.getElementById('atproto-pds');
    const identifierInput = document.getElementById('atproto-identifier');
    const passwordInput = document.getElementById('atproto-password');
    const inviteInput = document.getElementById('atproto-invite');

    const pdsUrl = normalize(pdsInput.value) || normalize(bootConfig && bootConfig.default_pds);
    const identifier = normalize(identifierInput.value);
    const password = passwordInput.value || '';
    const inviteCode = normalize(inviteInput.value);

    setMessage('atproto-message', '');
    if (!pdsUrl || !identifier || !password) {
        setMessage('atproto-message', 'Enter your PDS URL, handle, and password.');
        return;
    }

    setLoading('atproto-login-button', true, 'Sign In');
    try {
        const response = await fetch('/api/atproto/login', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ pds_url: pdsUrl, identifier: identifier, password: password })
        });

        if (!response.ok) {
            setMessage('atproto-message', await readErrorMessage(response, 'Sign in failed.'));
            return;
        }

        passwordInput.value = '';
        // Carry an invite typed on this screen into the URL so restoreSession
        // redeems it through the same single path as an invite link.
        if (inviteCode) {
            const url = new URL(window.location.href);
            url.searchParams.set('invite', inviteCode);
            window.history.replaceState({}, '', url.pathname + url.search + url.hash);
        }
        inviteInput.value = '';
        await restoreSession();
    } catch (error) {
        console.error('AT Protocol sign in failed:', error);
        setMessage('atproto-message', 'Could not reach the server.');
    } finally {
        setLoading('atproto-login-button', false);
    }
}

async function logout() {
    try {
        await fetch('/api/logout', { method: 'POST' });
    } catch (error) {
        console.error('Logout request failed:', error);
    }

    resetSession();
    showAuth();
}

async function joinConversation() {
    const inviteCode = normalize(document.getElementById('invite-code').value);
    const username = normalize(document.getElementById('username').value);

    if (!inviteCode || !username) {
        setMessage('auth-message', 'Please enter an invite code and your name.');
        return;
    }

    setLoading('join-button', true, 'Join Group');
    setMessage('auth-message', '');

    try {
        const response = await fetch('/api/conversations/join', {
            method: 'POST',
            headers: {
                'Content-Type': 'application/json'
            },
            body: JSON.stringify({ invite_code: inviteCode, username: username })
        });

        if (response.ok) {
            currentUser = username;
            currentUserId = username;
            document.getElementById('auth-section').classList.add('hidden');
            document.getElementById('app-section').classList.remove('hidden');
            loadConversations();
        } else {
            setMessage('auth-message', await response.text() || 'Failed to join group');
        }
    } catch (error) {
        console.error('Error:', error);
        setMessage('auth-message', 'Error joining group');
    } finally {
        setLoading('join-button', false);
    }
}

async function createConversation() {
    const name = normalize(document.getElementById('conversation-name').value);
    const username = normalize(document.getElementById('create-username').value);
    await createConversationWithName(name, username, 'auth-create-button');
}

async function createConversationFromApp() {
    const nameInput = document.getElementById('app-conversation-name');
    await createConversationWithName(normalize(nameInput.value), currentUser, 'app-create-button');
    nameInput.value = '';
}

async function createConversationWithName(name, username, buttonId) {
    setLoading(buttonId, true, 'Create Group');
    const messageId = currentUserId ? 'app-message' : currentAuthMessageId();
    setMessage(messageId, '');

    username = normalize(username);
    // AT Protocol accounts are already identified by their session, so only a
    // group name is needed there.
    const needsUsername = backend !== 'atproto';
    if (!name || (needsUsername && !username)) {
        setMessage(messageId, needsUsername ? 'Please enter a group name and your name.' : 'Please enter a group name.');
        setLoading(buttonId, false);
        return;
    }

    const payload = backend === 'atproto' ? { title: name } : { name: name, username: username };

    try {
        const response = await fetch('/api/conversations', {
            method: 'POST',
            headers: {
                'Content-Type': 'application/json'
            },
            body: JSON.stringify(payload)
        });

        if (handleUnauthorizedResponse(response)) {
            return;
        }

        if (response.ok) {
            const data = await response.json();
            // Only SQLite identifies accounts by the username typed here; an AT
            // Protocol session already knows the DID, which must not be replaced.
            if (backend !== 'atproto' && username) {
                currentUser = username || currentUser;
                currentUserId = username || currentUserId;
            }
            document.getElementById('auth-section').classList.add('hidden');
            document.getElementById('atproto-auth').classList.add('hidden');
            document.getElementById('app-section').classList.remove('hidden');
            selectedConversation = data;
            const createdName = data.name || data.title || name;
            setMessage(messageId, `Created ${createdName}. Invite code: ${data.invite_code}`);
            loadConversations();
            selectConversation(data);
            return;
        }

        const message = await readErrorMessage(response, 'Failed to create group');
        setMessage(messageId, message || 'Failed to create group');
    } catch (error) {
        console.error('Error:', error);
        setMessage(messageId, 'Error creating group');
    } finally {
        setLoading(buttonId, false);
    }
}

async function loadConversations() {
    try {
        const response = await fetch('/api/conversations');

        if (handleUnauthorizedResponse(response)) {
            return;
        }

        if (response.ok) {
            const conversations = await response.json();
            renderConversations(conversations);
        }
    } catch (error) {
        console.error('Error loading conversations:', error);
    }
}

function renderConversations(conversations) {
    const conversationsList = document.getElementById('conversations-list');
    conversationsList.innerHTML = '';

    if (conversations.length === 0) {
        conversationsList.innerHTML = '<p class="empty-state">No groups yet. Create one or join with an invite code.</p>';
        return;
    }

    conversations.forEach(conv => {
        const button = document.createElement('button');
        button.type = 'button';
        button.className = 'conversation-card';
        button.dataset.conversationId = conv.id;
        if (selectedConversation && selectedConversation.id === conv.id) {
            button.classList.add('active');
        }
        const hasNew = conv.new_count > 0;
        button.innerHTML = `<span class="conversation-name"></span><span class="conversation-meta"></span>${hasNew ? '<span class="new-dot"></span>' : ''}`;
        button.querySelector('.conversation-name').textContent = conv.name || conv.title || '';
        const meta = hasNew
            ? `Invite ${conv.invite_code} · ${conv.new_count} new`
            : `Invite ${conv.invite_code}`;
        button.querySelector('.conversation-meta').textContent = meta;
        button.onclick = () => selectConversation(conv);
        conversationsList.appendChild(button);
    });
}

function timeAgo(date) {
    const seconds = Math.floor((new Date() - date) / 1000);
    const intervals = [
        { label: 'y', seconds: 31536000 },
        { label: 'mo', seconds: 2592000 },
        { label: 'd', seconds: 86400 },
        { label: 'h', seconds: 3600 },
        { label: 'm', seconds: 60 },
        { label: 's', seconds: 1 },
    ];
    for (const interval of intervals) {
        const count = Math.floor(seconds / interval.seconds);
        if (count >= 1) {
            return `${count}${interval.label} ago`;
        }
    }
    return 'just now';
}

// formatDuration renders a clip length as m:ss, or h:mm:ss past an hour.
function formatDuration(ms) {
    if (!Number.isFinite(ms) || ms <= 0) {
        return '';
    }
    const seconds = Math.max(Math.round(ms / 1000), 1);
    const hours = Math.floor(seconds / 3600);
    const minutes = Math.floor((seconds % 3600) / 60);
    const rest = String(seconds % 60).padStart(2, '0');
    if (hours > 0) {
        return `${hours}:${String(minutes).padStart(2, '0')}:${rest}`;
    }
    return `${minutes}:${rest}`;
}

function showHome() {
    clearVideoPollTimer();
    selectedConversation = null;
    currentFeedSeenAt = null;
    document.getElementById('home-panel').classList.remove('hidden');
    document.getElementById('conversation-detail').classList.add('hidden');
    document.getElementById('videos-list').innerHTML = '<p class="empty-state">No waffles here yet.</p>';
    document.getElementById('upload-status').textContent = '';
    document.getElementById('upload-button').disabled = true;

    document.querySelectorAll('.conversation-card').forEach(card => {
        card.classList.remove('active');
    });
}

function selectConversation(conversation) {
    clearVideoPollTimer();
    selectedConversation = conversation;
    // Capture the threshold for per-video "New" dots BEFORE marking seen, so
    // this session's dots reflect what was new when the user opened.
    currentFeedSeenAt = conversation.last_seen_at ? new Date(conversation.last_seen_at) : null;
    document.getElementById('home-panel').classList.add('hidden');
    document.getElementById('conversation-detail').classList.remove('hidden');
    document.getElementById('selected-conversation-title').textContent = conversation.name || conversation.title || '';
    document.getElementById('invite-code-display').textContent = `Invite code: ${conversation.invite_code}`;
    const fileInput = document.getElementById('video-file');
    if (fileInput) {
        fileInput.value = '';
    }
    document.getElementById('file-picker-label').textContent = 'No video selected';
    document.getElementById('upload-button').disabled = true;
    document.getElementById('share-invite-button').disabled = false;
    document.getElementById('upload-status').textContent = '';
    const isOwner = conversation.role === 'owner';
    document.getElementById('owner-panel').classList.toggle('hidden', !isOwner);
    // AT Protocol space owners cannot leave their own space (the backend
    // rejects it with 409), so the button is hidden for them.
    const leaveButton = document.getElementById('leave-button');
    if (leaveButton) {
        leaveButton.classList.toggle('hidden', backend === 'atproto' && isOwner);
    }
    document.getElementById('rename-input').value = '';
    document.getElementById('manage-status').textContent = '';
    loadMembers(conversation.id);
    markConversationSeen(conversation.id);

    document.querySelectorAll('.conversation-card').forEach(card => {
        card.classList.toggle('active', card.dataset.conversationId === conversation.id);
    });

    loadVideos(conversation.id);
}

async function markConversationSeen(conversationId) {
    // Advance the server's last_seen so the home badge clears and future uploads
    // are the only ones badged. Fire-and-forget; failure just leaves a stale badge.
    try {
        const response = await fetch(`/api/conversations/${conversationId}/seen`, { method: 'POST' });
        if (handleUnauthorizedResponse(response)) {
            return;
        }
        if (response.ok) {
            loadConversations();
        }
    } catch (error) {
        console.error('Error marking conversation seen:', error);
    }
}

// normalizeMember accepts both member shapes: a bare username string (SQLite) or
// an object with DID, handle, and role (AT Protocol).
function normalizeMember(member) {
    if (typeof member === 'string') {
        return { id: member, name: member, role: '' };
    }
    const id = (member && (member.did || member.username)) || '';
    return {
        id: id,
        name: (member && (member.handle || member.username)) || id,
        role: (member && member.role) || ''
    };
}

async function loadMembers(conversationId) {
    const list = document.getElementById('members-list');
    list.innerHTML = '';
    try {
        const response = await fetch(`/api/conversations/${conversationId}/members`);
        if (handleUnauthorizedResponse(response)) {
            return;
        }
        if (!response.ok) {
            return;
        }
        const rawMembers = await response.json();
        if (!selectedConversation || selectedConversation.id !== conversationId) {
            return;
        }
        const members = (Array.isArray(rawMembers) ? rawMembers : (rawMembers && rawMembers.members) || []).map(normalizeMember);
        const conversation = selectedConversation || {};
        const ownerId = conversation.owner_did || conversation.owner_id || conversation.owner || '';
        const canManage = conversation.role === 'owner';
        members.forEach(member => {
            const row = document.createElement('div');
            row.className = 'member-row';
            const nameWrap = document.createElement('span');
            nameWrap.className = 'member-name';
            const nameEl = document.createElement('span');
            nameEl.textContent = member.name;
            nameWrap.appendChild(nameEl);
            if (member.role === 'owner' || (ownerId && member.id === ownerId)) {
                const badge = document.createElement('span');
                badge.className = 'owner-badge';
                badge.textContent = 'owner';
                nameWrap.appendChild(badge);
            }
            row.appendChild(nameWrap);
            if (canManage && member.id !== currentUserId) {
                const btn = document.createElement('button');
                btn.className = 'secondary-button member-remove';
                btn.type = 'button';
                btn.textContent = 'Remove';
                btn.onclick = () => removeMember(member);
                row.appendChild(btn);
            }
            list.appendChild(row);
        });
    } catch (error) {
        console.error('Error loading members:', error);
    }
}

async function copyInviteCode() {
    if (!selectedConversation) {
        return;
    }
    const code = selectedConversation.invite_code;
    try {
        await navigator.clipboard.writeText(code);
        setMessage('upload-status', 'Invite code copied.');
    } catch (error) {
        console.error('Copy failed:', error);
        window.prompt('Copy this invite code:', code);
    }
}

async function renameConversation() {
    if (!selectedConversation) return;
    const input = document.getElementById('rename-input');
    const name = (input.value || '').trim();
    const status = document.getElementById('manage-status');
    if (!name) { status.textContent = 'Enter a new name.'; return; }
    try {
        const renamePayload = backend === 'atproto' ? { title: name } : { name };
        const response = await fetch(`/api/conversations/${selectedConversation.id}/rename`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(renamePayload),
        });
        if (handleUnauthorizedResponse(response)) {
            return;
        }
        if (!response.ok) {
            status.textContent = response.status === 403 ? 'Only the owner can rename.' : 'Could not rename.';
            return;
        }
        const data = await response.json();
        const updatedName = data.name || data.title || name;
        selectedConversation.name = updatedName;
        selectedConversation.title = updatedName;
        document.getElementById('selected-conversation-title').textContent = updatedName;
        input.value = '';
        status.textContent = 'Group renamed.';
        loadConversations();
    } catch (error) {
        console.error('Error renaming:', error);
        status.textContent = 'Error renaming.';
    }
}

async function rotateInvite() {
    if (!selectedConversation) return;
    const status = document.getElementById('manage-status');
    if (!confirm('Generate a new invite code? The old code will stop working.')) return;
    try {
        const response = await fetch(`/api/conversations/${selectedConversation.id}/rotate-invite`, { method: 'POST' });
        if (handleUnauthorizedResponse(response)) {
            return;
        }
        if (!response.ok) {
            status.textContent = response.status === 403 ? 'Only the owner can rotate the code.' : 'Could not rotate code.';
            return;
        }
        const data = await response.json();
        selectedConversation.invite_code = data.invite_code;
        document.getElementById('invite-code-display').textContent = `Invite code: ${data.invite_code}`;
        status.textContent = 'New invite code generated.';
        loadConversations();
    } catch (error) {
        console.error('Error rotating invite:', error);
        status.textContent = 'Error rotating code.';
    }
}

async function removeMember(member) {
    if (!selectedConversation) return;
    if (!confirm(`Remove ${member.name} from the group?`)) return;
    const status = document.getElementById('manage-status');
    try {
        const response = await fetch(`/api/conversations/${selectedConversation.id}/members/${encodeURIComponent(member.id)}`, { method: 'DELETE' });
        if (handleUnauthorizedResponse(response)) {
            return;
        }
        if (!response.ok) {
            status.textContent = response.status === 403 ? 'Only the owner can remove members.' : 'Could not remove member.';
            return;
        }
        status.textContent = `${member.name} removed.`;
        loadMembers(selectedConversation.id);
    } catch (error) {
        console.error('Error removing member:', error);
        status.textContent = 'Error removing member.';
    }
}

async function leaveConversation() {
    if (!selectedConversation || !currentUserId) return;
    if (!confirm('Leave this group? You can rejoin with the invite code.')) return;
    const isOwner = selectedConversation.role === 'owner';
    try {
        const response = await fetch(`/api/conversations/${selectedConversation.id}/members/${encodeURIComponent(currentUserId)}`, { method: 'DELETE' });
        if (handleUnauthorizedResponse(response)) {
            return;
        }
        if (response.status === 409) {
            setMessage(isOwner ? 'manage-status' : 'upload-status', 'Group owners cannot leave their own group.');
            return;
        }
        if (!response.ok) {
            setMessage('upload-status', 'Could not leave the group.');
            return;
        }
        showHome();
        await loadConversations();
    } catch (error) {
        console.error('Error leaving group:', error);
        setMessage('upload-status', 'Error leaving group.');
    }
}

async function deleteVideo(videoId) {
    if (!confirm('Delete this waffle?')) {
        return;
    }
    try {
        const response = await fetch(`/api/videos/${videoId}`, { method: 'DELETE' });
        if (handleUnauthorizedResponse(response)) {
            return;
        }
        if (response.ok) {
            setMessage('upload-status', 'Waffle deleted.');
            if (selectedConversation) {
                loadVideos(selectedConversation.id);
            }
            return;
        }
        if (response.status === 403) {
            setMessage('upload-status', 'Only the uploader can delete this waffle.');
            return;
        }
        if (response.status === 409) {
            setMessage('upload-status', 'This waffle is still being published.');
            return;
        }
        setMessage('upload-status', await readErrorMessage(response, 'Could not delete waffle.'));
    } catch (error) {
        console.error('Error deleting video:', error);
        setMessage('upload-status', 'Error deleting waffle.');
    }
}

function uploadVideo() {
    const fileInput = document.getElementById('video-file');
    const uploadButton = document.getElementById('upload-button');
    const uploadStatus = document.getElementById('upload-status');
    const conversationId = selectedConversation && selectedConversation.id;

    if (!conversationId) {
        uploadStatus.textContent = 'Please select a group first.';
        return;
    }
    if (fileInput.files.length === 0) {
        uploadStatus.textContent = 'Please select a video file.';
        return;
    }

    const formData = new FormData();
    formData.append('file', fileInput.files[0]);
    formData.append('conversation_id', conversationId);

    const request = new XMLHttpRequest();
    setLoading('upload-button', true, 'Upload');
    uploadStatus.textContent = 'Starting upload…';

    request.upload.addEventListener('progress', event => {
        if (!event.lengthComputable) {
            uploadStatus.textContent = 'Uploading…';
            return;
        }
        const percent = Math.round((event.loaded / event.total) * 100);
        uploadStatus.textContent = `Uploading… ${percent}%`;
    });

    request.addEventListener('load', () => {
        setLoading('upload-button', false);
        if (request.status === 401) {
            handleSessionExpired();
            return;
        }
        if (request.status >= 200 && request.status < 300) {
            uploadStatus.textContent = 'Upload complete. Processing video…';
            fileInput.value = '';
            document.getElementById('file-picker-label').textContent = 'Choose a video';
            loadVideos(conversationId);
            return;
        }
        let errMsg = 'Upload failed';
        if (request.responseText) {
            try {
                const parsed = JSON.parse(request.responseText);
                errMsg = parsed.message || parsed.error || request.responseText;
            } catch {
                errMsg = request.responseText;
            }
        }
        uploadStatus.textContent = errMsg;
    });

    request.addEventListener('error', () => {
        setLoading('upload-button', false);
        uploadStatus.textContent = 'Upload failed. Please try again.';
    });

    request.open('POST', '/api/upload');
    request.send(formData);
}

async function shareInvite() {
    if (!selectedConversation) {
        return;
    }

    const url = `${window.location.origin}/?invite=${encodeURIComponent(selectedConversation.invite_code)}`;
    try {
        if (navigator.share) {
            await navigator.share({
                title: 'Join my Wednesday Waffle',
                url
            });
            return;
        }

        await navigator.clipboard.writeText(url);
        setMessage('upload-status', 'Invite link copied.');
    } catch (error) {
        console.error('Invite sharing failed:', error);
        window.prompt('Copy this invite link:', url);
    }
}

// Video statuses that mean the backend is still working on the upload.
const ACTIVE_VIDEO_STATUSES = ['pending', 'processing', 'publishing'];

// videoOwnerId reads the uploader's stable identity, preferring the explicit ID.
function videoOwnerId(video) {
    return video.uploader_id || video.uploader || '';
}

async function loadVideos(conversationId) {
    try {
        const response = await fetch(`/api/videos?conversation_id=${conversationId}`);

        if (handleUnauthorizedResponse(response)) {
            return;
        }
        if (!response.ok) {
            return;
        }

        const videos = await response.json();
        if (!selectedConversation || selectedConversation.id !== conversationId) {
            return;
        }
        const videosList = document.getElementById('videos-list');
        videosList.innerHTML = '';

        let hasActiveVideos = false;

        if (videos.length === 0) {
            videosList.innerHTML = '<p class="empty-state">No waffles here yet. Be the first to upload one!</p>';
            return;
        }

        // Only the newest ready video is allowed to preload metadata; the
        // rest get preload="none" plus a poster so the feed is cheap to
        // scroll and doesn't download every clip at once.
        const firstReadyIndex = videos.findIndex(v => v.stream_url);

        videos.forEach((video, index) => {
            const div = document.createElement('div');
            div.className = 'video-item';

            const header = document.createElement('div');
            header.className = 'video-header';

            const meta = document.createElement('p');
            meta.className = 'video-meta';
            const ts = video.uploaded_at || video.created_at;
            const when = ts ? timeAgo(new Date(ts)) : 'just now';
            const mine = videoOwnerId(video) === currentUserId;
            const isNew = currentFeedSeenAt
                && !mine
                && ts
                && new Date(ts) > currentFeedSeenAt;
            if (isNew) {
                const pill = document.createElement('span');
                pill.className = 'new-pill';
                pill.textContent = 'New';
                meta.appendChild(pill);
            }
            const labelText = document.createElement('span');
            const uploaderLabel = video.uploader || video.uploader_id || 'Unknown';
            labelText.textContent = `${uploaderLabel} · ${when}`;
            meta.appendChild(labelText);
            const formattedDuration = formatDuration(video.duration_ms);
            if (formattedDuration) {
                const duration = document.createElement('span');
                duration.className = 'duration-pill';
                duration.textContent = formattedDuration;
                meta.appendChild(duration);
            }
            header.appendChild(meta);

            // A published AT Protocol video is a record in the author's own space,
            // so their ready videos are deletable too. Videos still being
            // published (pending/processing) are not, because the backend would
            // reject the delete with 409 while the upload job is live.
            const canDelete = mine && (backend === 'atproto' ? (video.status === 'error' || video.status === 'ready') : true);
            if (canDelete) {
                const deleteButton = document.createElement('button');
                deleteButton.type = 'button';
                deleteButton.className = 'delete-video-button';
                deleteButton.textContent = 'Delete';
                deleteButton.onclick = () => deleteVideo(video.id);
                header.appendChild(deleteButton);
            }

            div.appendChild(header);

            if (ACTIVE_VIDEO_STATUSES.includes(video.status)) {
                hasActiveVideos = true;
                const status = document.createElement('p');
                status.className = 'video-status';
                status.textContent = video.status === 'publishing'
                    ? 'Publishing waffle…'
                    : 'Processing video…';
                div.appendChild(status);
            } else if (video.status === 'error') {
                const status = document.createElement('p');
                status.className = 'video-status video-status-error';
                status.textContent = 'Upload failed. Delete it and try again.';
                div.appendChild(status);
            }

            if (video.stream_url) {
                const player = document.createElement('video');
                player.controls = true;
                player.playsInline = true;
                player.preload = index === firstReadyIndex ? 'metadata' : 'none';
                player.src = video.stream_url;
                if (video.poster_url) {
                    player.poster = video.poster_url;
                }
                div.appendChild(player);
            }

            videosList.appendChild(div);
        });

        clearVideoPollTimer();
        if (hasActiveVideos && selectedConversation && selectedConversation.id === conversationId) {
            videoPollTimer = setTimeout(() => {
                videoPollTimer = null;
                loadVideos(conversationId);
            }, 3000);
        }
    } catch (error) {
        console.error('Error loading videos:', error);
    }
}