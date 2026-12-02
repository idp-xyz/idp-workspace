import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { App } from './App.tsx';
import { purgeLegacyTitles } from './Conversations.tsx';
import './styles.css';

purgeLegacyTitles(); // questions an earlier version of the shell kept as titles are the member's words: not kept in the browser (H6)

createRoot(document.getElementById('root')!).render(<StrictMode><App /></StrictMode>);
