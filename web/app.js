let currentUser = null;
let selectedConversation = null;

document.addEventListener('DOMContentLoaded', () => {
    registerServiceWorker();
    prefillInviteCode();
    bindFilePickerLabel();
    restoreSession();
});

function prefillInviteCode() {
    const inviteCode = new URLSearchParams(window.location.search).get('invite');
    if (inviteCode) {
        document.getElementById('invite-code').value = inviteCode;
    }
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
            return;
        }

        const data = await response.json();
        currentUser = data.username;
        document.getElementById('auth-section').classList.add('hidden');
        document.getElementById('app-section').classList.remove('hidden');
        renderConversations(data.conversations || []);
    } catch (error) {
        console.error('Error restoring session:', error);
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
    document.getElementById('app-section').classList.add('hidden');
    document.getElementById('auth-section').classList.remove('hidden');
    document.getElementById('conversation-detail').classList.add('hidden');
    document.getElementById('home-panel').classList.remove('hidden');
    document.getElementById('conversations-list').innerHTML = '';
    document.getElementById('videos-list').innerHTML = '<p class="empty-state">No waffles here yet.</p>';
    document.getElementById('upload-status').textContent = '';
    document.getElementById('upload-button').disabled = true;
    document.getElementById('share-invite-button').disabled = true;
}

async function joinConversation() {
    const inviteCode = document.getElementById('invite-code').value;
    const username = document.getElementById('username').value;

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
    const name = document.getElementById('conversation-name').value;
    const username = document.getElementById('username').value;
    await createConversationWithName(name, username, 'auth-create-button');
}

async function createConversationFromApp() {
    const nameInput = document.getElementById('app-conversation-name');
    await createConversationWithName(nameInput.value, currentUser, 'app-create-button');
    nameInput.value = '';
}

async function createConversationWithName(name, username, buttonId) {
    setLoading(buttonId, true, 'Create Group');
    const messageId = currentUser ? 'app-message' : 'auth-message';
    setMessage(messageId, '');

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
        button.innerHTML = `<span class="conversation-name"></span><span class="conversation-meta"></span>`;
        button.querySelector('.conversation-name').textContent = conv.name;
        button.querySelector('.conversation-meta').textContent = `Invite ${conv.invite_code}`;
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

    document.querySelectorAll('.conversation-card').forEach(card => {
        card.classList.toggle('active', card.dataset.conversationId === conversation.id);
    });

    loadVideos(conversation.id);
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

            videos.forEach(video => {
                const div = document.createElement('div');
                div.className = 'video-item';

                const meta = document.createElement('p');
                meta.className = 'video-meta';
                const when = timeAgo(new Date(video.uploaded_at));
                meta.textContent = `${video.uploader} · ${when}`;
                div.appendChild(meta);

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
                    player.preload = 'metadata';
                    player.src = video.stream_url;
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