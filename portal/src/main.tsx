import { render } from 'preact';
import { App } from './app';
import { registerUiFonts } from './fonts';
import './styles.css';

registerUiFonts();

const root = document.getElementById('app');
if (root) render(<App />, root);
