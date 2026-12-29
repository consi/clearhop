import '@fontsource-variable/overpass/wght.css';
import '@fontsource-variable/overpass/wght-italic.css';
import { render } from 'solid-js/web';
import './style.css';
import { App } from './ui/App.tsx';

render(() => <App />, document.getElementById('app')!);
