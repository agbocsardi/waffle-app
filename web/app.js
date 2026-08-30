let currentUser = null;
let selectedConversation = null;
// Snapshot of the selected conversation's last_seen_at, captured when the user
// opens it. Used to badge feed videos as "New". Captured (not refetched) so the
// 3s auto-refresh during transcoding doesn't wipe the dots mid-session.
let currentFeedSeenAt = null;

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
    restoreSession();
});

function getInviteCodeFromURL() {
    return new URLSearchParams(window.location.search).get('invite');
}

function prefillInviteCode() {
    const inviteCode = getInviteCodeFromURL();
    if (!inviteCode) {
        return;
    }
    const input = document.getElementById('invite-code');
    input.value = inviteCode;
    const usernameInput = document.getElementById('username');
    if (usernameInput) {
        usernameInput.focus();
    }
}

function showAuth() {
    document.getElementById('auth-loading').classList.add('hidden');
    document.getElementById('auth-section').classList.remove('hidden');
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

async function restoreSession() {
    try {
        const response = await fetch('/api/me');
        if (!response.ok) {
            showAuth();
            return;
        }

        const data = await response.json();
        currentUser = data.username;
        document.getElementById('auth-loading').classList.add('hidden');
        document.getElementById('auth-section').classList.add('hidden');
        document.getElementById('app-section').classList.remove('hidden');
        renderConversations(data.conversations || []);
        handlePendingInvite();
    } catch (error) {
        console.error('Error restoring session:', error);
        showAuth();
    }
}

async function handlePendingInvite() {
    const inviteCode = getInviteCodeFromURL();
    if (!inviteCode || !currentUser) {
        return;
    }

    try {
        const response = await fetch('/api/conversations/join', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ invite_code: inviteCode, username: currentUser })
        });

        if (response.ok) {
            setMessage('app-message', `Joined group with invite ${inviteCode}.`);
            loadConversations();
        } else if (response.status === 401) {
            setMessage('app-message', 'That invite code is invalid.');
        } else {
            const text = await response.text();
            setMessage('app-message', text || 'Could not join group.');
        }
    } catch (error) {
        console.error('Error joining from invite link:', error);
        setMessage('app-message', 'Error joining group.');
    }
}

async function logout() {
    try {
        await fetch('/api/logout', { method: 'POST' });
    } catch (error) {
        console.error('Logout request failed:', error);
    }

    currentUser = null;
    selectedConversation = null;
    currentFeedSeenAt = null;
    document.getElementById('app-section').classList.add('hidden');
    document.getElementById('conversation-detail').classList.add('hidden');
    document.getElementById('home-panel').classList.remove('hidden');
    document.getElementById('conversations-list').innerHTML = '';
    document.getElementById('videos-list').innerHTML = '<p class="empty-state">No waffles here yet.</p>';
    document.getElementById('upload-status').textContent = '';
    document.getElementById('upload-button').disabled = true;
    document.getElementById('share-invite-button').disabled = true;
    document.getElementById('create-username').value = '';
    document.getElementById('conversation-name').value = '';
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
    const messageId = currentUser ? 'app-message' : 'auth-message';
    setMessage(messageId, '');

    username = normalize(username);
    if (!name || !username) {
        setMessage(messageId, 'Please enter a group name and your name.');
        setLoading(buttonId, false);
        return;
    }

    try {
        const response = await fetch('/api/conversations', {
            method: 'POST',
            headers: {
                'Content-Type': 'application/json'
            },
            body: JSON.stringify({ name: name, username: username })
        });

        if (response.ok) {
            const data = await response.json();
            currentUser = username || currentUser;
            document.getElementById('auth-section').classList.add('hidden');
            document.getElementById('app-section').classList.remove('hidden');
            selectedConversation = data;
            setMessage(messageId, `Created ${data.name}. Invite code: ${data.invite_code}`);
            loadConversations();
            selectConversation(data);
        } else {
            const message = await response.text();
            setMessage(messageId, message || 'Failed to create group');
        }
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
        button.querySelector('.conversation-name').textContent = conv.name;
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

function showHome() {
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
    selectedConversation = conversation;
    // Capture the threshold for per-video "New" dots BEFORE marking seen, so
    // this session's dots reflect what was new when the user opened.
    currentFeedSeenAt = conversation.last_seen_at ? new Date(conversation.last_seen_at) : null;
    document.getElementById('home-panel').classList.add('hidden');
    document.getElementById('conversation-detail').classList.remove('hidden');
    document.getElementById('selected-conversation-title').textContent = conversation.name;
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
        if (response.ok) {
            loadConversations();
        }
    } catch (error) {
        console.error('Error marking conversation seen:', error);
    }
}

async function loadMembers(conversationId) {
    const list = document.getElementById('members-list');
    list.innerHTML = '';
    try {
        const response = await fetch(`/api/conversations/${conversationId}/members`);
        if (!response.ok) {
            return;
        }
        const members = await response.json();
        const owner = (selectedConversation && selectedConversation.owner) || '';
        const isOwner = selectedConversation && selectedConversation.role === 'owner';
        members.forEach(name => {
            const row = document.createElement('div');
            row.className = 'member-row';
            const nameWrap = document.createElement('span');
            nameWrap.className = 'member-name';
            const nameEl = document.createElement('span');
            nameEl.textContent = name;
            nameWrap.appendChild(nameEl);
            if (name === owner) {
                const badge = document.createElement('span');
                badge.className = 'owner-badge';
                badge.textContent = 'owner';
                nameWrap.appendChild(badge);
            }
            row.appendChild(nameWrap);
            if (isOwner && name !== currentUser) {
                const btn = document.createElement('button');
                btn.className = 'secondary-button member-remove';
                btn.type = 'button';
                btn.textContent = 'Remove';
                btn.onclick = () => removeMember(name);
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
        const response = await fetch(`/api/conversations/${selectedConversation.id}/rename`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ name }),
        });
        if (!response.ok) {
            status.textContent = response.status === 403 ? 'Only the owner can rename.' : 'Could not rename.';
            return;
        }
        const data = await response.json();
        selectedConversation.name = data.name;
        document.getElementById('selected-conversation-title').textContent = data.name;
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

async function removeMember(username) {
    if (!selectedConversation) return;
    if (!confirm(`Remove ${username} from the group?`)) return;
    const status = document.getElementById('manage-status');
    try {
        const response = await fetch(`/api/conversations/${selectedConversation.id}/members/${encodeURIComponent(username)}`, { method: 'DELETE' });
        if (!response.ok) {
            status.textContent = response.status === 403 ? 'Only the owner can remove members.' : 'Could not remove member.';
            return;
        }
        status.textContent = `${username} removed.`;
        loadMembers(selectedConversation.id);
    } catch (error) {
        console.error('Error removing member:', error);
        status.textContent = 'Error removing member.';
    }
}

async function leaveConversation() {
    if (!selectedConversation || !currentUser) return;
    if (!confirm('Leave this group? You can rejoin with the invite code.')) return;
    try {
        const response = await fetch(`/api/conversations/${selectedConversation.id}/members/${encodeURIComponent(currentUser)}`, { method: 'DELETE' });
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
        if (response.ok) {
            setMessage('upload-status', 'Waffle deleted.');
            if (selectedConversation) {
                loadVideos(selectedConversation.id);
            }
        } else {
            const text = await response.text();
            setMessage('upload-status', text || 'Could not delete waffle.');
        }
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
        if (request.status >= 200 && request.status < 300) {
            uploadStatus.textContent = 'Upload complete. Processing video…';
            fileInput.value = '';
            document.getElementById('file-picker-label').textContent = 'Choose a video';
            loadVideos(conversationId);
            return;
        }
        uploadStatus.textContent = request.responseText || 'Upload failed';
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

async function loadVideos(conversationId) {
    try {
        const response = await fetch(`/api/videos?conversation_id=${conversationId}`);
        
        if (response.ok) {
            const videos = await response.json();
            const videosList = document.getElementById('videos-list');
            videosList.innerHTML = '';

            let hasProcessingVideos = false;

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
                const when = timeAgo(new Date(video.uploaded_at));
                const isNew = currentFeedSeenAt
                    && video.uploader !== currentUser
                    && new Date(video.uploaded_at) > currentFeedSeenAt;
                if (isNew) {
                    const pill = document.createElement('span');
                    pill.className = 'new-pill';
                    pill.textContent = 'New';
                    meta.appendChild(pill);
                }
                const labelText = document.createElement('span');
                labelText.textContent = `${video.uploader} · ${when}`;
                meta.appendChild(labelText);
                header.appendChild(meta);

                if (video.uploader === currentUser) {
                    const deleteButton = document.createElement('button');
                    deleteButton.type = 'button';
                    deleteButton.className = 'delete-video-button';
                    deleteButton.textContent = 'Delete';
                    deleteButton.onclick = () => deleteVideo(video.id);
                    header.appendChild(deleteButton);
                }

                div.appendChild(header);

                if (video.status === 'pending' || video.status === 'processing') {
                    hasProcessingVideos = true;
                    const status = document.createElement('p');
                    status.className = 'video-status';
                    status.textContent = 'Processing video…';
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

            if (hasProcessingVideos && selectedConversation && selectedConversation.id === conversationId) {
                setTimeout(() => loadVideos(conversationId), 3000);
            }
        }
    } catch (error) {
        console.error('Error loading videos:', error);
    }
}